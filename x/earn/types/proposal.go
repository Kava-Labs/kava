package types

import (
	fmt "fmt"
	"strings"

	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	govcodec "github.com/cosmos/cosmos-sdk/x/gov/codec"
	govv1beta1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
)

const (
	// ProposalTypeCommunityPoolDeposit defines the type for a CommunityPoolDepositProposal
	ProposalTypeCommunityPoolDeposit = "CommunityPoolDeposit"
	// ProposalTypeCommunityPoolWithdraw defines the type for a CommunityPoolDepositProposal
	ProposalTypeCommunityPoolWithdraw = "CommunityPoolWithdraw"
)

// Assert CommunityPoolDepositProposal implements govtypes.Content at compile-time
var (
	_ govv1beta1.Content = &CommunityPoolDepositProposal{}
	_ govv1beta1.Content = &CommunityPoolWithdrawProposal{}
)

func init() {
	govv1beta1.RegisterProposalType(ProposalTypeCommunityPoolDeposit)
	govcodec.ModuleCdc.Amino.RegisterConcrete(&CommunityPoolDepositProposal{}, "kava/CommunityPoolDepositProposal", nil)
	govv1beta1.RegisterProposalType(ProposalTypeCommunityPoolWithdraw)
	govcodec.ModuleCdc.Amino.RegisterConcrete(&CommunityPoolWithdrawProposal{}, "kava/CommunityPoolWithdrawProposal", nil)
}

// NewCommunityPoolDepositProposal creates a new community pool deposit proposal.
func NewCommunityPoolDepositProposal(title, description string, amount sdk.Coin) *CommunityPoolDepositProposal {
	return &CommunityPoolDepositProposal{
		Title:       title,
		Description: description,
		Amount:      amount,
	}
}

// GetTitle returns the title of a community pool deposit proposal.
func (cdp *CommunityPoolDepositProposal) GetTitle() string { return cdp.Title }

// GetDescription returns the description of a community pool deposit proposal.
func (cdp *CommunityPoolDepositProposal) GetDescription() string { return cdp.Description }

// GetDescription returns the routing key of a community pool deposit proposal.
func (cdp *CommunityPoolDepositProposal) ProposalRoute() string { return RouterKey }

// ProposalType returns the type of a community pool deposit proposal.
func (cdp *CommunityPoolDepositProposal) ProposalType() string {
	return ProposalTypeCommunityPoolDeposit
}

// String implements fmt.Stringer
func (cdp *CommunityPoolDepositProposal) String() string {

	var b strings.Builder
	b.WriteString(fmt.Sprintf(`Community Pool Deposit Proposal:
  Title:       %s
  Description: %s
  Amount:   %s
`, cdp.Title, cdp.Description, cdp.Amount))
	return b.String()
}

// ValidateBasic rejects new proposals to deposit community funds into Earn.
func (*CommunityPoolDepositProposal) ValidateBasic() error {
	return sdkerrors.ErrNotSupported.Wrap("earn deposits are closed")
}

// NewCommunityPoolWithdrawProposal creates a new community pool deposit proposal.
func NewCommunityPoolWithdrawProposal(title, description string, amount sdk.Coin) *CommunityPoolWithdrawProposal {
	return &CommunityPoolWithdrawProposal{
		Title:       title,
		Description: description,
		Amount:      amount,
	}
}

// GetTitle returns the title of a community pool withdraw proposal.
func (cdp *CommunityPoolWithdrawProposal) GetTitle() string { return cdp.Title }

// GetDescription returns the description of a community pool withdraw proposal.
func (cdp *CommunityPoolWithdrawProposal) GetDescription() string { return cdp.Description }

// GetDescription returns the routing key of a community pool withdraw proposal.
func (cdp *CommunityPoolWithdrawProposal) ProposalRoute() string { return RouterKey }

// ProposalType returns the type of a community pool withdraw proposal.
func (cdp *CommunityPoolWithdrawProposal) ProposalType() string {
	return ProposalTypeCommunityPoolWithdraw
}

// String implements fmt.Stringer
func (cdp *CommunityPoolWithdrawProposal) String() string {

	var b strings.Builder
	b.WriteString(fmt.Sprintf(`Community Pool Withdraw Proposal:
  Title:       %s
  Description: %s
  Amount:   %s
`, cdp.Title, cdp.Description, cdp.Amount))
	return b.String()
}

// ValidateBasic stateless validation of a community pool multi-spend proposal.
func (cdp *CommunityPoolWithdrawProposal) ValidateBasic() error {
	err := govv1beta1.ValidateAbstract(cdp)
	if err != nil {
		return err
	}
	return cdp.Amount.Validate()
}
