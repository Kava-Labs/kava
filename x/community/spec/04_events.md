<!--
order: 4
-->

# Events

The community module emits the following events:

## Handlers

### MsgFundCommunityPool

| Type    | Attribute Key | Attribute Value     |
| ------- | ------------- | ------------------- |
| message | module        | community           |
| message | action        | fund_community_pool |
| message | sender        | {senderAddress}     |
| message | amount        | {amountCoins}       |

## PayoutAccumulatedStakingRewards

When the community account pays a nonzero amount to the fee collector,
the module emits this event alongside the bank transfer events.

```json
{
  "type": "staking_rewards_paid",
  "attributes": [
    {
      "key": "staking_reward_amount",
      "value": "{{sdk.Coins transferred to the fee collector}}",
      "index": true
    }
  ]
}
```
