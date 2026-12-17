package types

import "github.com/cosmos/gogoproto/proto"

// The legacy protobuf types still refer to these slices and String methods.
type Periods []Period
type CoreRewards []CoreReward
type PartnerRewards []PartnerReward

func (p *Params) String() string { return proto.CompactTextString(p) }
func (p *Period) String() string { return proto.CompactTextString(p) }

// DefaultParams describes the permanent, inactive state returned to existing clients.
func DefaultParams() Params { return Params{} }
