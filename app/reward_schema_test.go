package app

import (
	"encoding/hex"
	"reflect"
	"testing"

	cdctypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/cosmos/gogoproto/protoc-gen-gogo/descriptor"
	"github.com/stretchr/testify/require"

	community "github.com/kava-labs/kava/x/community/types"
	incentive "github.com/kava-labs/kava/x/incentive/types"
	kavadist "github.com/kava-labs/kava/x/kavadist/types"
)

// Encoded by v0.28.2 with a switch at Unix time 1750000000, live rate 2.5 and override 100.
const legacyCommunityParamsHex = "0a060880c3bbc206121332353030303030303030303030303030303030" +
	"1a15313030303030303030303030303030303030303030"

func TestRewardSchemas(t *testing.T) {
	// Only current descriptors belong in the global registry.
	require.Equal(t, reflect.TypeOf(&community.Params{}), proto.MessageType("kava.community.v1beta1.Params"))
	require.Nil(t, proto.MessageType("kava.kavadist.v1beta1.Params"))
	require.Nil(t, proto.FileDescriptor("kava/kavadist/v1beta1/params.proto"))

	_, params := descriptor.ForMessage(&community.Params{})
	require.Len(t, params.Field, 1)
	require.Equal(t, int32(2), params.Field[0].GetNumber())
	require.Equal(t, "staking_rewards_per_second", params.Field[0].GetName())
	_, genesis := descriptor.ForMessage(&kavadist.GenesisState{})
	require.Empty(t, genesis.Field)

	checkReserved := func(msg *descriptor.DescriptorProto, number int32, name string) {
		t.Helper()
		require.Contains(t, msg.ReservedName, name)
		for _, r := range msg.ReservedRange {
			if r.GetStart() <= number && number < r.GetEnd() {
				return
			}
		}
		t.Fatalf("%s should reserve tag %d", msg.GetName(), number)
	}
	checkReserved(params, 1, "upgrade_time_disable_inflation")
	checkReserved(params, 3, "upgrade_time_set_staking_rewards_per_second")
	checkReserved(genesis, 1, "params")
	checkReserved(genesis, 2, "previous_block_time")

	for _, file := range []string{"apy", "claims", "params", "query"} {
		require.Nil(t, proto.FileDescriptor("kava/incentive/v1beta1/"+file+".proto"))
	}
	_, retired := descriptor.ForMessage(&incentive.GenesisState{})
	require.Empty(t, retired.Field)
	for i, name := range []string{
		"params", "usdx_reward_state", "hard_supply_reward_state", "hard_borrow_reward_state",
		"delegator_reward_state", "swap_reward_state", "usdx_minting_claims", "hard_liquidity_provider_claims",
		"delegator_claims", "swap_claims", "savings_reward_state", "savings_claims", "earn_reward_state", "earn_claims",
	} {
		checkReserved(retired, int32(i+1), name)
	}
}

func TestStoredCommunityUpdateParams(t *testing.T) {
	SetSDKConfig()
	// v0.28.2 governance Any with a live rate of 2.5 and a scheduled override of 100.
	bz, err := hex.DecodeString(
		"0a272f6b6176612e636f6d6d756e6974792e763162657461312e4d7367557064617465506172616d731263" +
			"0a2b6b617661313064303779323635676d6d757674347a30773961773838306a6e73723730306a7868386371351234" +
			legacyCommunityParamsHex)
	require.NoError(t, err)
	cdc := MakeEncodingConfig().Marshaler
	var stored cdctypes.Any
	cdc.MustUnmarshal(bz, &stored)
	var msg sdk.Msg
	require.NoError(t, cdc.UnpackAny(&stored, &msg))
	want := community.NewMsgUpdateParams(authtypes.NewModuleAddress(govtypes.ModuleName),
		community.NewParams(sdk.MustNewDecFromStr("2.5")))
	require.Equal(t, &want, msg)
	require.NoError(t, msg.ValidateBasic())
}
