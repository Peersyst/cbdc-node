# Spoke-side contracts

Solidity we author for the Besu spoke. These are **not** modifications of
`cosmos/solidity-ibc-eureka` — that repository is deploy-and-configure only,
and forking it would forfeit the upstream audit, which after DEC-28 is the
only external audit anywhere in this system.

## `HondurasCBDC.sol`

The spoke-side representation of a cbdc-node-native token, registered with
`ICS20Transfer.setCustomERC20(denom, token)` **before the first packet**.

Why it has to exist: ICS-20 carries only the denom string, so name, symbol and
decimals never cross the boundary. Left alone, `ICS20Transfer` auto-deploys an
`IBCERC20` whose `name()` returns the raw trace — `transfer/client-1/acbdc`
rather than "Honduras CBDC". That cannot be corrected afterwards:
`IBCERC20.setMetadata` existed in v1.0.0–v2.0.0 and was **removed in v3.0.0**
with the AccessManager migration, and `main` is byte-identical to the tag.

Pre-registration wins the same way genesis-seeded bank metadata wins on the
Cosmos side: `_getOrCreateIBCERC20` consults the mapping first and only
auto-deploys when it is empty.

⚠️ **This is a deploy-order requirement, not a fix-up.** `setCustomERC20`
reverts once a denom is mapped, so the window closes at the first packet.

⚠️ **It needs review in its own right.** `setCustomERC20` validates nothing
about the address it is handed, and this contract holds mint and burn
authority over spoke-side value.
