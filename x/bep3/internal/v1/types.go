// Package v1 contains the on-disk types used by the old BEP3 migrations.
package v1

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/cometbft/cometbft/crypto/tmhash"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

type (
	AssetParams   []AssetParam
	AssetSupplies []AssetSupply
	AtomicSwaps   []AtomicSwap
)

// ID uses the original swap ID encoding. The v1 creation message allowed
// an empty remote sender and lower-cased this field when present.
func (s AtomicSwap) ID() []byte {
	data := bytes.Clone(s.RandomNumberHash)
	data = append(data, s.Sender...)
	data = append(data, strings.ToLower(s.SenderOtherChain)...)
	return tmhash.Sum(data)
}

func (a AssetParam) Validate() error {
	if err := sdk.ValidateDenom(a.Denom); err != nil {
		return fmt.Errorf("invalid asset: %w", err)
	}
	limit := a.SupplyLimit
	if limit.Limit.IsNil() || limit.TimeBasedLimit.IsNil() || limit.Limit.IsNegative() ||
		limit.TimeBasedLimit.IsNegative() || limit.TimeBasedLimit.GT(limit.Limit) {
		return fmt.Errorf("invalid supply limit for %s", a.Denom)
	}
	if a.CoinID < 0 || a.DeputyAddress.Empty() || a.MinBlockLock > a.MaxBlockLock ||
		a.FixedFee.IsNil() || a.FixedFee.IsNegative() || a.MinSwapAmount.IsNil() ||
		a.MaxSwapAmount.IsNil() || !a.MinSwapAmount.IsPositive() || a.MinSwapAmount.GT(a.MaxSwapAmount) {
		return fmt.Errorf("invalid swap parameters for %s", a.Denom)
	}
	return nil
}

func (s AssetSupply) Validate(denom string) error {
	for _, coin := range []sdk.Coin{s.IncomingSupply, s.OutgoingSupply, s.CurrentSupply, s.TimeLimitedCurrentSupply} {
		if coin.IsNil() || !coin.IsValid() || coin.Denom != denom {
			return fmt.Errorf("invalid supply at key %q", denom)
		}
	}
	if !s.IncomingSupply.IsZero() || !s.OutgoingSupply.IsZero() {
		return fmt.Errorf("pending supply for %s: incoming %s, outgoing %s", denom, s.IncomingSupply, s.OutgoingSupply)
	}
	return nil
}

// ValidateCompleted rejects both unclaimed and refundable swaps, even when
// the corresponding supply counters are zero.
func (s AtomicSwap) ValidateCompleted() error {
	if s.Status != SWAP_STATUS_COMPLETED {
		return fmt.Errorf("unsettled or unknown swap status %d", s.Status)
	}
	if s.Direction != SWAP_DIRECTION_INCOMING && s.Direction != SWAP_DIRECTION_OUTGOING {
		return fmt.Errorf("invalid swap direction %d", s.Direction)
	}
	if len(s.Amount) != 1 || s.Amount[0].IsNil() || !s.Amount.IsValid() ||
		len(s.RandomNumberHash) != tmhash.Size || s.ExpireHeight == 0 || s.Timestamp <= 0 ||
		s.Sender.Empty() || s.Recipient.Empty() || strings.TrimSpace(s.RecipientOtherChain) == "" {
		return fmt.Errorf("invalid completed swap")
	}
	return nil
}
