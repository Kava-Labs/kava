package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestProbeOutput(t *testing.T) {
	const (
		phase = "resume"
		test  = "TestUpgradeReplayCandidate"
	)
	img := image{commit: strings.Repeat("a", 40), goVersion: "1.27.5"}
	header := fmt.Sprintf("phase=resume revision=%s go=go1.27.5\n", img.commit)
	pass := "--- PASS: " + test + " (0.10s)\n"
	output := "=== RUN   " + test + "\n" + header + pass + "PASS\n"
	if err := checkProbe(output, img, phase, test); err != nil {
		t.Fatal(err)
	}
	for reason, bad := range map[string]string{
		"no matching test": "testing: warning: no tests to run\nPASS\n",
		"wrong test":       header + "--- PASS: TestUpgradeReplay (0.10s)\n",
		"skipped":          header + "--- SKIP: " + test + " (0.10s)\n",
		"wrong phase":      strings.Replace(output, phase, "restart", 1),
		"stale image":      strings.Replace(output, img.commit, strings.Repeat("b", 40), 1),
		"wrong toolchain":  strings.Replace(output, img.goVersion, "1.22.8", 1),
		"quoted header":    "log: " + header + pass,
		"extra header":     output + header,
		"extra test":       output + "--- PASS: TestOther (0.10s)\n",
	} {
		if err := checkProbe(bad, img, phase, test); err == nil {
			t.Errorf("accepted %s", reason)
		}
	}
}

func TestCommitHashes(t *testing.T) {
	const height = 42
	var output strings.Builder
	digits := []string{"A", "B", "C", "D"}
	want := make([]string, len(digits))
	for i, digit := range digits {
		want[i] = strings.Repeat(digit, 64)
		fmt.Fprintf(&output, "commit %d %s\nPASS\n", height+i+1, want[i])
	}
	text := output.String()
	control, _, _ := strings.Cut(text, "commit 44")
	if got, err := commitHashes(control, height, 1); err != nil || !slices.Equal(got, want[:1]) {
		t.Fatalf("control commit = %v, %v", got, err)
	}
	got, err := commitHashes(text, height, len(want))
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("upgrade commits = %v, %v", got, err)
	}
	for reason, bad := range map[string]string{
		"missing":         strings.SplitN(text, "commit 46", 2)[0],
		"repeated height": strings.Replace(text, "commit 45", "commit 44", 1),
		"wrong height":    strings.Replace(text, "commit 43", "commit 42", 1),
		"extra commit":    text + "commit 47 " + want[0] + "\n",
		"malformed extra": text + "commit 47 truncated\n",
		"invalid hash":    strings.Replace(text, want[0], strings.Repeat("X", 64), 1),
	} {
		if _, err := commitHashes(bad, height, len(want)); err == nil {
			t.Errorf("accepted %s", reason)
		}
	}
}

func TestRunArgsIsolation(t *testing.T) {
	img := image{id: "sha256:" + strings.Repeat("a", 64)}
	const inputs = "/saved block inputs"
	for _, home := range []string{"", "/scratch copy"} {
		args := runArgs(img, "control", "TestUpgradeReplay", inputs, home)
		mounts := []string{"type=bind,src=" + inputs + ",dst=/inputs,readonly"}
		if home != "" {
			mounts = append(mounts, "type=bind,src="+home+",dst=/work")
		}
		for _, arg := range []string{
			"--pull=never", "--network=none", "--read-only", img.id, "^TestUpgradeReplay$",
			fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "WD_INPUTS=/inputs", "WD_PHASE=control",
		} {
			if !slices.Contains(args, arg) {
				t.Errorf("missing %q in %v", arg, args)
			}
		}
		var got []string
		for i, arg := range args {
			if arg == "--mount" {
				got = append(got, args[i+1])
			}
		}
		slices.Sort(got)
		slices.Sort(mounts)
		if !slices.Equal(got, mounts) || slices.Contains(args, "WD_HOME=/work") != (home != "") {
			t.Errorf("unexpected mounts for home %q: %v", home, args)
		}
	}
}
