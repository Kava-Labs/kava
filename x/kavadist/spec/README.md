<!--
order: 0
title: "KavaDist Overview"
parent:
  title: "kavadist"
-->

# `x/kavadist`

KavaDist retains the community pool multi-spend proposal and two read-only
queries. Multi-spend proposals use the distribution fee pool and reject
blocked recipients. The `balance` query reports the coins in the `kavadist`
module account. The legacy `params` query always returns an inactive module
with empty schedules and recipient lists.

Consensus version 2 removes inflation, infrastructure payouts and block
events. The migration deletes the module's clock and parameter subspace
and revokes mint permission. The `kavadist` and `kava-fund` accounts keep
their balances. Importing an older genesis discards the schedules and
revokes any imported mint permission on `kavadist`.

Community-funded staking rewards are paid by `x/community`.
