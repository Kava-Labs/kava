<!--
order: 3
-->

# Messages

Both wallet exits take a sender, a validator and a positive integer amount
in the validator's bKAVA denomination. The sender must have enough spendable
bKAVA, and Liquid must have enough backing shares on that validator. The
restored shares must be worth at least one whole ukava.

```json
{
  "sender": "kava1gepm4nwzz40gtpur93alv9f9wm5ht4l0hzzw9d",
  "validator": "kavavaloper1ypjp0m04pyp73hwgtc0dgkx0e9rrydeckewa42",
  "amount": {
    "amount": "1234000000",
    "denom": "bkava-kavavaloper1ypjp0m04pyp73hwgtc0dgkx0e9rrydeckewa42"
  }
}
```

## MsgBurnDerivative

`kava tx liquid burn [amount]` restores one staking share per bKAVA base
unit to the sender's delegation. The response reports the shares received.
The delegation remains staked until the holder chooses to undelegate.

## MsgBurnUndelegate

`kava tx liquid burn-undelegate [amount]` restores the shares and immediately
starts the standard staking unbonding period for just those shares. Existing
delegation shares stay in place. A grant for `MsgBurnDerivative` does not
authorize this message.

The response reports the actual increase in the unbonding balance and the
scheduled completion time. If staking rejects the request or the increase
is zero, the entire message rolls back, including the burn. Normal transaction
fees can still apply.

Staking rounds each unbonding to whole ukava. Splitting an exit can reduce
the total credit or leave a balance too small to redeem on its own. Slashing
during unbonding may also reduce the eventual payment.

## Historical messages

`MsgMintDerivative` remains registered for historical decoding. It has no
executable transaction route.
