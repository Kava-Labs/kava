package settlement

import (
	"bytes"
	"fmt"
	"maps"
	"slices"

	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/kava-labs/kava/x/earn/types"
	hard "github.com/kava-labs/kava/x/hard/types"
	savings "github.com/kava-labs/kava/x/savings/types"
)

type vaultReturn struct {
	vault  types.VaultRecord
	assets sdk.Coin
	rows   []Allocation
}

type savingsPlan struct {
	vaults   []vaultReturn
	direct   savings.Deposits
	retained sdk.Coins
	// Keys to delete or replace in Earn. The only surviving records are
	// HARD vaults and the corresponding owner shares.
	changed   [][]byte
	remaining map[string][]byte
}

func missingAmount(c sdk.Coin) bool { return c.Amount.IsNil() }

// Read the real keys as well as the encoded depositors. Savings custody must
// cover every entry exactly, including any assets we are leaving in place.
func (s SavingsSettlement) deposits(
	ctx sdk.Context, balances sdk.Coins, earn sdk.AccAddress,
) (sdk.Coins, savings.Deposits, error) {
	var saved sdk.Coins
	var direct savings.Deposits
	it := ctx.KVStore(s.SavingsKey).Iterator(nil, nil)
	defer it.Close()
	for ; it.Valid(); it.Next() {
		var d savings.Deposit
		if err := s.Codec.Unmarshal(it.Value(), &d); err != nil {
			return nil, nil, fmt.Errorf("decode Savings deposit %X: %w", it.Key(), err)
		}
		if !bytes.Equal(it.Key(), savingsKey(d.Depositor)) || sdk.VerifyAddressFormat(d.Depositor) != nil ||
			d.Amount.Empty() || slices.ContainsFunc(d.Amount, missingAmount) || d.Validate() != nil {
			return nil, nil, fmt.Errorf("invalid Savings deposit at %X", it.Key())
		}
		var short bool
		balances, short = balances.SafeSub(d.Amount...)
		if short {
			return nil, nil, fmt.Errorf("insufficient Savings custody for %s", d.Depositor)
		}
		if d.Depositor.Equals(earn) {
			saved = d.Amount
		} else {
			direct = append(direct, d)
		}
	}
	if !balances.Empty() {
		return nil, nil, fmt.Errorf("unassigned Savings balance %s", balances)
	}
	return saved, direct, nil
}

// Only the stored HARD deposit matters here. Do not accrue interest or
// withdraw from HARD to pay Savings depositors.
func (s SavingsSettlement) hardDeposit(raw []byte, earn sdk.AccAddress) (sdk.Coins, error) {
	if raw == nil {
		return nil, nil
	}
	var d hard.Deposit
	if err := s.Codec.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("decode Earn HARD deposit: %w", err)
	}
	missingIndex := slices.ContainsFunc(d.Index, func(f hard.SupplyInterestFactor) bool { return f.Value.IsNil() })
	if !d.Depositor.Equals(earn) || d.Amount.Empty() || slices.ContainsFunc(d.Amount, missingAmount) ||
		missingIndex || len(d.Index) != len(d.Amount) || d.Validate() != nil {
		return nil, fmt.Errorf("invalid Earn HARD deposit")
	}
	for _, coin := range d.Amount {
		factor, ok := d.Index.GetInterestFactor(coin.Denom)
		if !ok || factor.LT(sdk.OneDec()) {
			return nil, fmt.Errorf("invalid HARD interest factor for %s", coin.Denom)
		}
	}
	return d.Amount, nil
}

// Both strategies share the same owner records. AllocateVault checks the
// Savings share totals. Track the outstanding HARD supply separately.
type inventory struct {
	savingsPlan
	saved, lent sdk.Coins
	hardLeft    map[string]sdk.Dec
	positions   map[string][]Position
}

// Vault keys sort before owner keys, then by denomination and raw address
// respectively. Close the iterator before applying any writes.
func (s SavingsSettlement) planVaults(ctx sdk.Context, saved, lent sdk.Coins) (savingsPlan, error) {
	if err := s.Vaults.GetAllowedVaults(ctx).Validate(); err != nil {
		return savingsPlan{}, fmt.Errorf("invalid Earn configuration: %w", err)
	}
	inv := inventory{
		savingsPlan: savingsPlan{remaining: make(map[string][]byte)},
		saved:       saved, lent: lent, hardLeft: make(map[string]sdk.Dec), positions: make(map[string][]Position),
	}
	it := ctx.KVStore(s.EarnKey).Iterator(nil, nil)
	defer it.Close()
	for ; it.Valid(); it.Next() {
		var err error
		switch {
		case bytes.HasPrefix(it.Key(), types.VaultRecordKeyPrefix):
			err = inv.addVault(ctx, s, it.Key(), it.Value())
		case bytes.HasPrefix(it.Key(), types.VaultShareRecordKeyPrefix):
			err = inv.addOwner(s.Codec, it.Key(), it.Value())
		default:
			return savingsPlan{}, fmt.Errorf("unexpected Earn key %X", it.Key())
		}
		if err != nil {
			return savingsPlan{}, err
		}
	}
	// The old withdrawal path could also leave a HARD deposit after
	// deleting the last shares. Leave it in HARD for its own settlement.
	for _, coin := range inv.lent {
		config, ok := s.Vaults.GetAllowedVault(ctx, coin.Denom)
		if !ok || !config.IsStrategyAllowed(types.STRATEGY_TYPE_HARD) || inv.saved.AmountOf(coin.Denom).IsPositive() {
			return savingsPlan{}, fmt.Errorf("unmatched Earn HARD deposit %s", coin)
		}
	}
	for _, denom := range slices.Sorted(maps.Keys(inv.hardLeft)) {
		if !inv.hardLeft[denom].IsZero() {
			return savingsPlan{}, fmt.Errorf("unaccounted Earn shares for %s", denom)
		}
	}
	for i := range inv.vaults {
		v := &inv.vaults[i]
		rows, err := AllocateVault(v.vault, v.assets, inv.positions[v.assets.Denom])
		if err != nil {
			return savingsPlan{}, err
		}
		v.rows = rows
	}
	// A legacy withdrawal could delete the last shares while leaving assets
	// in Savings. Each live vault consumed its entire denomination above,
	// including any assets it inherited on reopening. With all shares accounted
	// for, only denominations without a vault remain in Earn's deposit.
	inv.retained = inv.saved
	return inv.savingsPlan, nil
}

func (inv *inventory) addVault(ctx sdk.Context, s SavingsSettlement, key, raw []byte) error {
	var v types.VaultRecord
	if err := s.Codec.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("decode Earn vault %X: %w", key, err)
	}
	denom := v.TotalShares.Denom
	if !bytes.Equal(key, slices.Concat(types.VaultRecordKeyPrefix, types.VaultKey(denom))) ||
		v.Validate() != nil || !v.TotalShares.Amount.IsInValidRange() || !v.TotalShares.IsPositive() {
		return fmt.Errorf("invalid Earn vault at %X", key)
	}
	config, ok := s.Vaults.GetAllowedVault(ctx, denom)
	if !ok {
		return fmt.Errorf("missing strategy for %s", denom)
	}
	if config.IsStrategyAllowed(types.STRATEGY_TYPE_HARD) {
		inv.hardLeft[denom] = v.TotalShares.Amount
		amount := inv.lent.AmountOf(denom)
		if !amount.IsPositive() || inv.saved.AmountOf(denom).IsPositive() {
			return fmt.Errorf("invalid HARD backing for %s", denom)
		}
		inv.lent = inv.lent.Sub(sdk.NewCoin(denom, amount))
		inv.remaining[string(key)] = bytes.Clone(raw)
		return nil
	}
	assets := sdk.NewCoin(denom, inv.saved.AmountOf(denom))
	if !config.IsStrategyAllowed(types.STRATEGY_TYPE_SAVINGS) || !assets.IsPositive() {
		return fmt.Errorf("invalid Savings backing for %s", denom)
	}
	inv.saved = inv.saved.Sub(assets)
	inv.positions[denom] = nil
	inv.vaults = append(inv.vaults, vaultReturn{vault: v, assets: assets})
	inv.changed = append(inv.changed, bytes.Clone(key))
	return nil
}

func (inv *inventory) addOwner(cdc codec.BinaryCodec, key, raw []byte) error {
	var r types.VaultShareRecord
	if err := cdc.Unmarshal(raw, &r); err != nil {
		return fmt.Errorf("decode Earn owner %X: %w", key, err)
	}
	if !bytes.Equal(key, slices.Concat(types.VaultShareRecordKeyPrefix, types.DepositorVaultSharesKey(r.Depositor))) ||
		sdk.VerifyAddressFormat(r.Depositor) != nil || len(r.Shares) == 0 ||
		slices.ContainsFunc(r.Shares, func(v types.VaultShare) bool { return v.Amount.IsNil() }) || r.Validate() != nil {
		return fmt.Errorf("invalid Earn owner at %X", key)
	}
	var keep types.VaultShares
	for _, share := range r.Shares {
		denom := share.Denom
		if _, paying := inv.positions[denom]; paying {
			inv.positions[denom] = append(inv.positions[denom], Position{Owner: r.Depositor, Shares: share})
			continue
		}
		total, ok := inv.hardLeft[denom]
		if !ok {
			return fmt.Errorf("owner shares without a vault for %s", denom)
		}
		if share.Amount.GT(total) {
			return fmt.Errorf("insufficient HARD vault shares for %s", denom)
		}
		inv.hardLeft[denom] = total.Sub(share.Amount)
		keep = append(keep, share)
	}
	if len(keep) == len(r.Shares) {
		inv.remaining[string(key)] = bytes.Clone(raw)
		return nil
	}
	inv.changed = append(inv.changed, bytes.Clone(key))
	if len(keep) > 0 {
		r.Shares = keep
		inv.remaining[string(key)] = cdc.MustMarshal(&r)
	}
	return nil
}
