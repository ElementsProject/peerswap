### Incoming swap requests

PeerSwap now checks that the requesting peer has an active channel with the
specified short channel ID. The bundled CLN plugin and LND daemon require no
configuration changes or database migration for this check. It applies only
to new requests. Disabling new swaps still allows existing swaps to resume.

#### Monitoring and automation

[`listswaprequests`](./usage.md#misc) keeps previously saved entries but omits
requests rejected during the initial checks. An empty history does not tell
you whether peers have sent requests.

If a peer returns `swap request declined`, treat the request as rejected.
This message covers failures in the initial policy, channel, capacity and
payment route checks. Update scripts that match specific error strings.
The message alone does not identify which check failed.

#### Custom Go clients

If you implement or mock `swap.LightningClient`, add
`HasChannel(peerID, scid string) (bool, error)`. Match the connected peer's
node ID and the short channel ID against the same active channel. Accept both
`100x2x3` and `100:2:3` formats. Return `(false, nil)` if no channel matches
and an error if the lookup fails. PeerSwap declines the request in either case.

### Upgrading PeerSwap

Restarting PeerSwap has no ill effect to the accompanying CLN or LND node. Unlike other atomic swaps PeerSwap does not jam the channels with "HODL invoices" so there is no undefined behavior during temporary PeerSwap downtime.

Prior to upgrading PeerSwap you must first be certain no swaps are currently in progress.

To check for active swaps run:

 - lnd: `pscli listactiveswaps`
 - cln: `lightning-cli peerswap-listactiveswaps`

Proceed only if the command succeeds and the list is empty.

### RPC token (LND only)

All gRPC and REST calls now require a token, including local requests.
Before upgrading, check that your web UI and any other clients support
[bearer tokens](usage.md#rpc-access-lnd). An old `pscli` cannot list
swaps or stop the new daemon.

1. Run `pscli stop` with the old CLI before replacing either binary.
2. Update both `peerswapd` and `pscli`. Start the new daemon with the
   existing data directory so it can create `auth.token`.
3. Run `pscli listactiveswaps` with the new CLI. It reads the token
   automatically when both programs use the same default data directory.
   For a custom location, set `PEERSWAP_TOKENFILE` to the token file path.

### Pending transactions

Keep the wallet and chain backend online while a local claim or refund
is awaiting confirmation. These swaps remain in the active list until
the transaction has three Bitcoin confirmations or two Liquid confirmations.
After a restart, PeerSwap reuses the saved transaction. It does not raise
the fee or sign a replacement automatically.

Some older records contain only the claim transaction ID. If the claim
stays pending, check that ID in the wallet and verify that the chain
backend is synced. PeerSwap needs the original signed transaction to
rebroadcast it. Keep the wallet and database intact while investigating.

An opening with an uncertain broadcast result stays pending. If the
wallet cannot resolve it, inspect the wallet and node logs before taking
further action. Keep the database and wallet backups. Do not downgrade
while any swap is pending. Older versions cannot resume the new states.

### Restarting CLN peerswap
 - cln: `lightning-cli plugin stop peerswap; lightning-cli plugin start /PATH/TO/peerswap`

#### Keep incoming swap requests disabled

Disable incoming requests while waiting for active swaps to complete.

 - lnd: `pscli allowswaprequests --allow_swaps=false`
 - cln: `lightning-cli peerswap-allowswaprequests 0`

After restarting, verify that `allow_new_swaps` is still false.

 - lnd: `pscli reloadpolicy`
 - cln: `lightning-cli peerswap-reloadpolicy`

#### Upgrade failures

If active swaps block a database format upgrade, PeerSwap stops before
changing the format. In that case, finish the swaps with the previous
version. Once the new version has started processing swaps, older
versions cannot resume the new pending states.
