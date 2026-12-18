<!--
order: 1
-->

# Concepts

## Community Pool

The x/community module contains the community pool funds and provides proposal
handlers to manage community pool funds.

### Funding

The x/community module account can be funded by any account sending a
community/FundCommunityPool message. These funds may be deposited/withdrawn to
lend via the CommunityPoolLendDepositProposal &
CommunityPoolLendWithdrawProposal.

### Rewards

At the start of each block, `x/community` multiplies the elapsed time by
`staking_rewards_per_second` and adds the previous fractional remainder.
It caps the result at the community account's balance in the staking
denomination, transfers whole units to the fee collector and carries the
remainder into the next block. The first block initializes the clock.
