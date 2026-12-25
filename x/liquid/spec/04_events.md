<!--
order: 4
-->

# Events

## Both wallet exits

A successful burn emits one `burn_derivative` event.

| Attribute | Value |
| --- | --- |
| `delegator` | Holder's account address |
| `validator` | Canonical validator operator address |
| `amount` | Validator-specific bKAVA coin burned |
| `shares_transferred` | Shares removed from Liquid |
| `shares_received` | Shares restored to the holder |
| `delegated_amount` | Whole staking tokens represented by those shares |

## MsgBurnUndelegate

The wallet exit also emits an `unbond` event.

| Attribute | Value |
| --- | --- |
| `validator` | Canonical validator operator address |
| `amount` | Newly credited staking coin |
| `unbonding_amount` | Increase in the unbonding balance, including when entries merge |
| `completion_time` | Scheduled completion time in RFC 3339 format |

For the separate Router exit from Earn, `unbond.amount` retains the requested
amount. Read `unbonding_amount` for the actual credit on both paths.
