package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/kava-labs/kava/tests/upgrade/internal/checkpoint"
)

type image struct {
	id, commit, goVersion string
}

type apps struct {
	old, candidate image
}

// Compile from separate trees so no dependency replacements or candidate
// production code can leak into the previous release.
func buildApps(ctx context.Context, log io.Writer, ref string, offline bool) (apps, error) {
	dir, err := os.MkdirTemp("", "kava-upgrade-*")
	if err != nil {
		return apps{}, fmt.Errorf("create temporary build directory: %w", err)
	}
	defer os.RemoveAll(dir)
	candidate, err := stageSource(ctx, filepath.Join(dir, "candidate"), ref)
	if err != nil {
		return apps{}, err
	}
	old, err := stageSource(ctx, filepath.Join(dir, "base"), checkpoint.BaseCommit)
	if err != nil {
		return apps{}, err
	}
	// The adapter is Go test code in the chosen revision. Only the common
	// probe compiles against the previous release.
	probe, err := os.ReadFile(filepath.Join(candidate.dir, commonProbe))
	if err != nil {
		return apps{}, fmt.Errorf("candidate must include %s: %w", commonProbe, err)
	}
	if _, err := os.Stat(filepath.Join(candidate.dir, candidateProbe)); err != nil {
		return apps{}, fmt.Errorf("candidate must include %s: %w", candidateProbe, err)
	}
	if err := stageFile(old.dir, commonProbe, probe); err != nil {
		return apps{}, err
	}
	var pair apps
	pair.old, err = old.build(ctx, log, offline)
	if err != nil {
		return apps{}, err
	}
	pair.candidate, err = candidate.build(ctx, log, offline)
	return pair, err
}

var imageID = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

func (src *source) build(ctx context.Context, log io.Writer, offline bool) (image, error) {
	if err := src.fingerprint(); err != nil {
		return image{}, err
	}
	fmt.Fprintf(log, "revision %s go%s build sha256 %s\n", src.commit, src.goVersion, src.digest)
	tag := "kava-upgrade:" + src.digest
	inspect := func() (string, error) {
		format := `{{.Id}} {{index .Config.Labels "dev.kava.upgrade.source"}}`
		out, err := exec.CommandContext(ctx, "docker", "image", "inspect", "--format", format, tag).Output()
		if err != nil {
			return "", fmt.Errorf("inspect local %s: %w", tag, err)
		}
		id, label, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
		if !imageID.MatchString(id) || label != src.digest {
			return "", fmt.Errorf("unexpected image ID or source label for %s", tag)
		}
		return id, nil
	}
	id, err := inspect()
	if err != nil {
		if offline {
			return image{}, fmt.Errorf("offline mode requires a matching local image: %w", err)
		}
		build := exec.CommandContext(ctx, "docker", "build", "--load", "--tag", tag,
			"--build-arg", "COMMIT="+src.commit, "--build-arg", "GO_VERSION="+src.goVersion,
			"--label", "dev.kava.upgrade.source="+src.digest, src.dir)
		build.Stdout, build.Stderr = os.Stderr, os.Stderr
		if err := build.Run(); err != nil {
			return image{}, fmt.Errorf("build %s: %w", src.commit, err)
		}
		id, err = inspect()
		if err != nil {
			return image{}, err
		}
	}
	fmt.Fprintln(log, "image", id)
	return image{id, src.commit, src.goVersion}, nil
}

func runArgs(img image, phase, test, inputs, home string) []string {
	const env = "--env"
	args := []string{"run", "--rm", "--pull=never", "--network=none", "--read-only",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "--tmpfs", "/tmp",
		env, "HOME=/tmp", env, "GOMEMLIMIT=24GiB", env, "GOMAXPROCS=8",
		env, "WD_INPUTS=/inputs", env, "WD_PHASE=" + phase,
		"--mount", "type=bind,src=" + inputs + ",dst=/inputs,readonly"}
	if home != "" {
		args = append(args, env, "WD_HOME=/work", "--mount", "type=bind,src="+home+",dst=/work")
	}
	return append(args, img.id, "-test.run", "^"+test+"$", "-test.v")
}

func (img image) probe(ctx context.Context, log io.Writer, phase, inputs, home string) (string, error) {
	test := "TestUpgradeReplay"
	if phase == "resume" || phase == "restart" {
		test += "Candidate"
	}
	start := time.Now()
	var output bytes.Buffer
	// #nosec G204 -- Fixed Docker flags, validated image ID and absolute cache paths. No shell.
	cmd := exec.CommandContext(ctx, "docker", runArgs(img, phase, test, inputs, home)...)
	cmd.Stdout = io.MultiWriter(log, &output)
	cmd.Stderr = cmd.Stdout
	// Let docker forward termination to the test before removing the copy.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	const shutdownTimeout = 30 * time.Second
	cmd.WaitDelay = shutdownTimeout
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("run %s: %w", phase, err)
	}
	text := output.String()
	if err := checkProbe(text, img, phase, test); err != nil {
		return "", err
	}
	fmt.Fprintf(log, "%s elapsed %s\n", phase, time.Since(start).Round(time.Millisecond))
	return text, nil
}

// go test exits zero when its filter matches nothing.
func checkProbe(text string, img image, phase, test string) error {
	expected := fmt.Sprintf("phase=%s revision=%s go=go%s\n", phase, img.commit, img.goVersion)
	if !strings.Contains("\n"+text, "\n"+expected) || strings.Count(text, "phase=") != 1 ||
		strings.Count(text, "--- PASS: ") != 1 || !strings.Contains(text, "\n--- PASS: "+test+" (") {
		return fmt.Errorf("%s did not pass with revision %s and Go %s", test, img.commit, img.goVersion)
	}
	return nil
}
