<!--
order: 2
-->

# State

## Module account

The `liquid` module account holds the backing delegations and has the
`Burner` permission. Its address is `kava1gggszchqvw2l65my03mak6q5qfhz9cn2g0px29`.

## Genesis and storage

Liquid has no module-specific genesis fields or persistent store. Auth
stores the module account, Bank records the bKAVA balances and supply, and
Staking records delegations and unbonding entries.
