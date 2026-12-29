<!--
order: 6
-->

# Begin Block

At the start of each block the module checks active member proposals. A first-past-the-post proposal can pass as soon as the share of members who voted yes reaches the committee's threshold. A deadline proposal waits until its deadline. At the deadline the module closes any proposal that falls short as failed. Closing a proposal deletes it and its votes.

```go
// BeginBlocker runs at the start of every block.
func BeginBlocker(ctx sdk.Context, _ abci.RequestBeginBlock, k Keeper) {
	k.ProcessProposals(ctx)
}
```
