[![Go Report Card](https://goreportcard.com/badge/trezor/blockbook)](https://goreportcard.com/report/trezor/blockbook)

# Blockbook

## BTG contributor and upstream credit

Edward Iskra ([MentalNomad](https://github.com/MentalNomad)) is the contributor of this Bitcoin Gold adaptation and source snapshot. GPT Astra performed substantial coding work on the BTG changes. The bulk of the code was forked from [Trezor’s Blockbook](https://github.com/trezor/blockbook), whose authors retain credit for their work. Upstream copyright and licensing notices are retained; see [COPYING](COPYING). This snapshot was prepared on 2026-12-19 and is not an official upstream or Bitcoin Gold release.

## Bitcoin Gold candidate

This branch extends Trezor [v0.6.0](https://github.com/trezor/blockbook/releases/tag/v0.6.0)
(`6e1299a`). The private notarynet CI build labels it `0.6.0-btg-candidate.3`.
The community mainnet service has separate, unknown build provenance.

Use Linux AMD64 with Go 1.25.3 and RocksDB 9.10 as provided by the paired
explorer builder. In the source root inside that builder, run the following
commands. Each generator run replaces the previous output.

```sh
go test -mod=readonly -count=1 -tags=unittest ./bchain/coins/btg ./server ./build/tools
go run -mod=readonly ./build/templates/generate.go bgold_testnet3
cp build/pkg-defs/blockbook/blockchaincfg.json /tmp/btg-testnet3.json
go run -mod=readonly ./build/templates/generate.go bgold_notarynet
cp build/pkg-defs/blockbook/blockchaincfg.json /tmp/btg-notarynet.json
go build -mod=readonly -trimpath -buildvcs=false -o build/blockbook -ldflags "-s -w -X github.com/trezor/blockbook/common.version=0.6.0-btg-candidate.3" .
```

Use operator-supplied Core nodes, separate index directories, private RPC
credentials and distinct loopback listeners. The notarynet signing challenge
must match Core. See the paired explorer's `NOTARYNET-OPERATOR.md` and
`integration/Run-NotarynetCI.sh` for an isolated example. Open
`/notarizations` on the notarynet instance or request
`/api/v2/notarizations?height=972514`. The latest 50 notes are a display
window. The API can follow an older branch and reports missing ancestry
as a gap. A failed feed page cannot contribute notes to a corrected retry.

Local coverage includes regtest, Testnet3 genesis with fixture-only loopback
download permission, and a private development notarynet. Public Testnet3
history and production deployment remain unqualified.

**Blockbook** is a back-end service for Trezor Suite. The main features of **Blockbook** are:

-   index of addresses and address balances of the connected block chain
-   fast index search
-   simple blockchain explorer
-   websocket, API and legacy Bitcore Insight compatible REST interfaces
-   support of multiple coins (Bitcoin and Ethereum type) with easy extensibility to other coins
-   scripts for easy creation of debian packages for backend and blockbook

## Build and installation instructions

Officially supported platform is **Debian Linux** and **AMD64** architecture.

Memory and disk requirements for initial synchronization of **Bitcoin mainnet** are around 32 GB RAM and over 180 GB of disk space. After initial synchronization, fully synchronized instance uses about 10 GB RAM.
Other coins should have lower requirements, depending on the size of their block chain. Note that fast SSD disks are highly
recommended.

User installation guide is [here](<https://wiki.trezor.io/User_manual:Running_a_local_instance_of_Trezor_Wallet_backend_(Blockbook)>).

Developer build guide is [here](/docs/build.md).

Contribution guide is [here](CONTRIBUTING.md).

## Implemented coins

Blockbook currently supports over 30 coins. The Trezor team implemented

-   Bitcoin, Bitcoin Cash, Zcash, Dash, Litecoin, Bitcoin Gold, Ethereum, Ethereum Classic, Dogecoin, Namecoin, Vertcoin, DigiByte, Liquid

the rest of coins were implemented by the community.

Testnets for some coins are also supported, for example:

-   Bitcoin Testnet, Bitcoin Cash Testnet, ZCash Testnet, Ethereum Testnets (Sepolia, Hoodi)

List of all implemented coins is in [the registry of ports](/docs/ports.md).

## Common issues when running Blockbook or implementing additional coins

#### Out of memory when doing initial synchronization

How to reduce memory footprint of the initial sync:

-   disable rocksdb cache by parameter `-dbcache=0`, the default size is 500MB
-   run blockbook with parameter `-workers=1`. This disables bulk import mode, which caches a lot of data in memory (not in rocksdb cache). It will run about twice as slowly but especially for smaller blockchains it is no problem at all.

Please add your experience to this [issue](https://github.com/trezor/blockbook/issues/43).

#### Error `internalState: database is in inconsistent state and cannot be used`

Blockbook was killed during the initial import, most commonly by OOM killer.
By default, Blockbook performs the initial import in bulk import mode, which for performance reasons does not store all data immediately to the database. If Blockbook is killed during this phase, the database is left in an inconsistent state.

See above how to reduce the memory footprint, delete the database files and run the import again.

Check [this](https://github.com/trezor/blockbook/issues/89) or [this](https://github.com/trezor/blockbook/issues/147) issue for more info.

#### Running on Ubuntu

[This issue](https://github.com/trezor/blockbook/issues/45) discusses how to run Blockbook on Ubuntu. If you have some additional experience with Blockbook on Ubuntu, please add it to [this issue](https://github.com/trezor/blockbook/issues/45).

#### My coin implementation is reporting parse errors when importing blockchain

Your coin's block/transaction data may not be compatible with `BitcoinParser` `ParseBlock`/`ParseTx`, which is used by default. In that case, implement your coin in a similar way we used in case of [zcash](https://github.com/trezor/blockbook/tree/master/bchain/coins/zec) and some other coins. The principle is not to parse the block/transaction data in Blockbook but instead to get parsed transactions as json from the backend.

## Data storage in RocksDB

Blockbook stores data the key-value store RocksDB. Database format is described [here](/docs/rocksdb.md).

## API

Blockbook API is described [here](/docs/api.md).

## Environment variables

List of environment variables that affect Blockbook's behavior is [here](/docs/env.md).

## Security Note

WebSocket origin checks are not enforced by default. If you expose Blockbook without a proxy that restricts origins, it is your responsibility to configure the origin allowlist (or equivalent controls). See `docs/env.md` for details.

## Backup scope

Code snapshot of reviewed revision e96edf3fc68580ba79cc311b0d4a4626b2a13dc7. This export deliberately omits workflow definitions, internal review records, private deployment settings, runtime data and some synthetic secret-bearing fixtures. Original source lineage stays in the authoritative development checkout; this supplemental root commit is for reconstruction, not for merging as upstream history. Candidate qualification is not production readiness.
