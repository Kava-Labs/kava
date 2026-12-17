<!--
order: 0
title: "KavaDist Overview"
parent:
  title: "kavadist"
-->

# `x/kavadist`

KavaDist handles community pool multi-spend proposals. These proposals use
the distribution fee pool and reject blocked recipients.

The KavaDist balance and parameters queries were removed in v0.29. To check
the module's holdings, get the address from
`GET /cosmos/auth/v1beta1/module_accounts/kavadist` and query
`GET /cosmos/bank/v1beta1/balances/{address}`. Follow bank pagination to
retrieve every denomination. Use a pre-upgrade node for historical schedules.

Consensus version 2 removes inflation, infrastructure payouts and block
events. The migration deletes the module's clock and parameter subspace
and revokes mint permission. The `kavadist` and `kava-fund` accounts keep
their balances. Importing an older genesis discards the schedules and
revokes any imported mint permission on `kavadist`.

Community-funded staking rewards are paid by `x/community`.
