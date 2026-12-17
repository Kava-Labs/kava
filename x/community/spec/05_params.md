<!--
order: 5
-->

# Parameters

`staking_rewards_per_second` is the nonnegative decimal rate in base units
of the staking denomination per second. Governance can update this rate.

The wire format retains `upgrade_time_disable_inflation` and
`upgrade_time_set_staking_rewards_per_second` for compatibility. Updates
must leave these fields at their zero values.
