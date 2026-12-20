### Upgrading PeerSwap

Restarting PeerSwap has no ill effect to the accompanying CLN or LND node. Unlike other atomic swaps PeerSwap does not jam the channels with "HODL invoices" so there is no undefined behavior during temporary PeerSwap downtime.

Prior to upgrading PeerSwap you must first be certain no swaps are currently in progress.

To check for active swaps run:

 - lnd: `pscli listactiveswaps`
 - cln: `lightning-cli peerswap-listactiveswaps`

If no swaps are returned you can safely upgrade peerswap.

### RPC token (LND only)

Upgrade `peerswapd` and `pscli` together. Use the old `pscli` to stop the
old daemon before replacing either binary. The new daemon requires a token
for all gRPC and REST calls, including local requests. The new `pscli` reads
the token file automatically. Configure third-party clients and custom data
directories as described in [RPC access](usage.md#rpc-access-lnd).

### Restarting LND peerswapd
 - lnd: `pscli stop; /PATH/TO/peerswapd`

### Pending transactions

Keep the wallet and chain backend online while a local claim or refund
is awaiting confirmation. These swaps remain in the active list until
the transaction has three Bitcoin confirmations or two Liquid confirmations.
After a restart, PeerSwap reuses the saved transaction. It does not raise
the fee or sign a replacement automatically.

An opening with an uncertain broadcast result stays pending. If the
wallet cannot resolve it, inspect the wallet and node logs before taking
further action. Keep the database and wallet backups. Do not downgrade
while any swap is pending. Older versions cannot resume the new states.

### Restarting CLN peerswap
 - cln: `lightning-cli plugin stop peerswap; lightning-cli plugin start /PATH/TO/peerswap`

#### Temporarily disable new incoming swap requests

If you want to upgrade PeerSwap but are currently waiting for active swaps to complete you may want to temporarily disable acceptance of new incoming swap requests.

 - lnd: `pscli allowswaprequests --allow_swaps=false`
 - cln: `lightning-cli peerswap-allowswaprequests 0`

To enable swaps again run: 

 - lnd: `pscli allowswaprequests --allow_swaps=false`
 - cln: `lightning-cli peerswap-allowswaprequests 1`

To display the current setting run:

 - lnd: `pscli reloadpolicy`
 - cln: `lightning-cli peerswap-reloadpolicy`

Note: `allowswaprequests` will be enabled every time you start or restart PeerSwap.

#### Upgrade failures

PeerSwap has a safety feature where it will not upgrade the database format if it sees active swaps. If you have active swaps running and try to upgrade, peerswap will not start up. You should see an error message in your logs. This allows you to downgrade PeerSwap to the older version in order to complete previous swaps.
