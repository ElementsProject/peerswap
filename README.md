> [!WARNING]
> **PeerSwap will reach end of life on April 30, 2027.**
>
> PeerSwap does peer-to-peer atomic swaps that rebalance Lightning channels using on-chain bitcoin or LBTC. We have decided to retire PeerSwap and focus on other Lightning infrastructure. Because PeerSwap handles real funds, we are winding it down carefully rather than just letting development stop.
>
> If you run PeerSwap, upgrade to v7.0.2, stop starting new swaps, and disable incoming swap requests so your node does not accept new swaps from peers. v7.0.2 fixes the issues in the security advisories published on GitHub (https://github.com/ElementsProject/peerswap/security/advisories). New issues have been reported since, and some of them can put funds at risk. We are putting the limited time we have for PeerSwap into the most serious confirmed ones, and we cannot promise all of them will be fixed.
>
> To disable incoming swap requests:
>
> - Core Lightning: `lightning-cli peerswap-allowswaprequests 0`
> - LND: `pscli allowswaprequests --allow_swaps=false`
>
> Let your open swaps finish or refund, and keep your node online until they do. Once you have no open swaps, we recommend you stop running PeerSwap.
>
> Until April 30, 2027, we will only ship critical bug fixes and security fixes. After that, we will archive the repository. The code will stay public under the MIT license, and anyone who wants to fork it and keep it going is free to.
>
> Thank you to Yusuke Shimizu for maintaining PeerSwap, to everyone who contributed to the project or ran it, and to the researchers who reported issues responsibly.

> [!CAUTION]
> **Liquid network security incident — new L-BTC swaps disabled in v7.0.1.**
>
> v7.0.1 disables new L-BTC swap requests in both directions. Existing swap
> recovery mechanisms remain enabled, but recovery depends on network
> availability and the state of the recovered chain and is not guaranteed.
> Keep your PeerSwap data and wallet backups, and keep your Liquid backend
> configured for recovery. Bitcoin swaps are unchanged by this update.
>
> See the [Liquid Network statement](https://x.com/Liquid_BTC/status/2096696272447218108)
> and follow [@Liquid_BTC](https://x.com/Liquid_BTC) for official updates.
> This notice will be updated as more information becomes available.
> Last updated: 2026-09-07 UTC.

![peerswap logo](./docs/img/peerswap-logo.png)
# PeerSwap

*Disclaimer: PeerSwap is beta-grade software.*

*We currently only recommend using PeerSwap with small balances or on signet/testnet*

*THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.*

*The PeerSwap project is not responsible for how you deploy, distribute, or integrate Peerswap. Please refer to your local system administrator, PaaS provider, or appliance distributor. A few community Docker examples can be found [here](https://github.com/tiero/peerswap-box) and [here](https://github.com/vilm3r/docker-peerswap). PeerSwap cannot provide official Docker containers for these reasons:*

* *PeerSwap CLN plugin must be in the same Docker container as CLN due to how plugins work.*
* *PeerSwap LND daemon currently has an issue with Docker's internal networking, therefore the daemon needs to be run inside the same container as LND. [Read more](docs/docker.md).*

PeerSwap enables Lightning Network nodes to balance their channels by facilitating atomic swaps with direct peers. PeerSwap enhances decentralization of the Lightning Network by enabling all nodes to be their own swap provider. No centralized coordinator, no 3rd party rent collector, and lowest cost channel balancing means small nodes can better compete with large nodes.

- [PeerSwap](#peerswap)
  - [Project Status](#project-status)
  - [Get Involved](#get-involved)
  - [Getting Started](#getting-started)
    - [Setup](#setup)
    - [Usage](#usage)
    - [Upgrading](#upgrading)
  - [Further Information](#further-information)
    - [FAQ](#faq)
    - [Signet Testing](#signet-testing)
      - [Core Lightning](#core-lightning)
      - [LND](#lnd)
    - [Development](#development)
      - [Development: Buf CLI Description](#development-buf-cli-description)
        - [Usage](#usage-1)
      - [Using Devcontainer](#using-devcontainer)

## Project Status

PeerSwap is beta-grade software that can be run as a [Core Lightning](https://github.com/ElementsProject/lightning) plugin or as a standalone daemon/CLI with [LND](https://github.com/lightningnetwork/lnd)

As we don't have a proven fee model for swaps yet, we only allow swaps with allowlisted peers.

PeerSwap allows two different types of swaps:

- [Swap-in:](./docs/peer-protocol.md#summary) trading an onchain-asset for Lightning outbound liquidity
- [Swap-out:](./docs/peer-protocol.md#summary-1) trading an onchain-asset for Lightning inbound liquidity

We have a detailed [Spec-draft](./docs/peer-protocol.md) available for review and reimplementation.

## Get Involved
Join our Discord to meet other PeerSwap node operators, for support, or to get involved with development as we work toward adding more features and usability improvements.

<a href="https://discord.gg/wpNv3PG8G2" rel="some text">![Peerswap Discord](https://discordapp.com/api/guilds/905126649224388629/widget.png?style=banner2)</a>

Follow <a href="https://twitter.com/PeerswapLN">@PeerSwapLN on Twitter</a> to keep up with project announcements.

## Getting Started

### Setup
PeerSwap is usable with both Core Lightning and LND implementations:

To run PeerSwap as a Core Lightning plugin, see the [CLN setup guide](./docs/setup_cln.md).

To run PeerSwap as a standalone daemon with LND, see the [LND setup guide](./docs/setup_lnd.md).

To run Elements for L-BTC swaps, see the [Elements setup guide](./docs/setup_elementsd.md).

To run LWK for L-BTC swaps, see the [LWK setup guide](./docs/setup_lwk.md).

> **Important**
> Liquid mainnet L-BTC swaps require a backend that follows the post-[ELIP 203](https://raw.githubusercontent.com/ElementsProject/ELIPs/main/elip-0203.mediawiki) chain tip. When using Elements RPC, run Elements 23.3.1 or newer; Elements 23.3.3 is recommended.

> **Note**
> Most of the benefits of PeerSwap come from using L-BTC. Swaps using L-BTC are more private, faster, and avoid the mainchain blockchain during high fee environments that can make swaps uneconomical.

### Usage

See the [Usage guide](./docs/usage.md) for instructions on how to use PeerSwap.

### Upgrading
See the [Upgrade guide](./docs/upgrade.md) for instructions to safely upgrade your PeerSwap binary.


## Further Information
### FAQ

* What is the difference between BTC and L-BTC Swaps?
  * ![btc vs l-btc](./docs/img/btc_lbtc.png)
* Why should use PeerSwap instead of centralized markets for submarine swaps?
  * More Reliable - PeerSwap is significantly more reliable because you are not reliant on unknown channel balances, random network degradation, and slow routing attempts as often occur with multi-hop routes.
  * Lower Cost - PeerSwap is the lowest cost because there is no 3rd party coordinator or intermediary nodes to collect rent.
  * More Private - Swaps are entirely between two consenting nodes. Nobody else is able to record details like who swapped.
* What is the difference between [splicing](https://github.com/lightning/bolts/pull/863) and PeerSwap?
  * Both PeerSwap and splicing (through Phoenix Wallet) are now usable on mainnet. Splicing is in general better, though PeerSwap can be attractive more for L-BTC swaps that don't touch the mainnet blockchain at all. Splicing and PeerSwap L-BTC swaps are both good for mainnet efficiency.
* What is the difference between [liquidity-ads](https://github.com/lightning/bolts/pull/878) and PeerSwap?
  * Liquidity Ads is a great way to lease new channels to be opened toward you for the purpose of gaining incoming capacity. New channels add new capacity in a desired direction but only once.
  * PeerSwap lets you repeatedly refill your existing channels at a cost lower than opening, closing, and maintaining additional channels.
* Why PeerSwap instead of opening more channels?
  * PeerSwap can be more tolerant of onchain confirmation delay than LN channel open/close so BTC onchain fee rates could be lower. Large service providers like stores often close channels when they are depleted because it is capital inefficient to leave them open while unbalanced. Channel closing is often unexpectedly expensive so it is beneficial to reduce the frequency of channel closures.
  * It is more capital efficient to refill channels that already exist rather than open yet more channels with the same peer in order to improve your routing capacity.
  * PeerSwap nodes have the option of alternate swap assets. For example Liquid L-BTC can be faster and with greater transaction privacy (with some trade offs). Additional optional swap methods can be added to PeerSwap for users who want them without affecting users who don't.
* Why test with Signet instead of Testnet?
  * PeerSwap supports Bitcoin testnet3 but we strongly recommend instead testing with [Bitcoin Signet](https://en.bitcoin.it/wiki/Signet). Testnet has significant reliability problems like often no blocks, or too many blocks, or sometimes 10,000 block reorgs. If your goal is to test software integrations dealing with chaotic situations like reorgs or for race conditions you should be using regtest where you have control of that chaos.

### Signet Testing

#### Core Lightning
For a Core Lightning Bitcoin signet / Liquid testnet setup guide see this [guide](./docs/signetguide_cln.md).

#### LND
For a LND Bitcoin signet / Liquid testnet setup guide see this [guide](./docs/signetguide_lnd.md).

### Development

PeerSwap uses the [nix](https://nixos.org/download.html) package manager for a simple development environment. In order to start hacking, install nix, [golang](https://golang.org/doc/install) and run `nix-shell`. This will fetch all dependencies (except golang).

#### Linting Go Changes

Run `make lint` before sending changes for review. The target runs `golangci-lint` against your local modifications, so new code must be lint-clean even if legacy issues remain elsewhere in the tree. If your branch does not track `origin/main`, set `LINT_BASE` to the commit or branch you want to diff against (for example, `make lint LINT_BASE=upstream/main`). Use `make lint/fix` when automatic fixes are desired.

#### Development: Buf CLI Description

In this project, we utilize Buf CLI to streamline the development environment for Protocol Buffers (protobuf).Buf is a powerful tool for managing the build, linting, formatting, and validation processes for protobuf files in a consistent and efficient manner.

##### Usage

See the [Usage guide](./docs/usage_buf.md) for instructions on how to use Buf.

#### Using Devcontainer

To use devcontainer for development, follow these steps:

1. Install [Visual Studio Code](https://code.visualstudio.com/) and the [Remote - Containers](https://marketplace.visualstudio.com/items?itemName=ms-vscode-remote.remote-containers) extension.
2. Open the PeerSwap repository in Visual Studio Code.
3. When prompted to reopen the repository in a container, click "Reopen in Container".
4. The development environment will be set up automatically inside the container.
5. Hit `direnv allow`.
