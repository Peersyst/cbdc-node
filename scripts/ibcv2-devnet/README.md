# IBC v2 devnet

Three local chains, three IBC v2 paths, and a real relayer. Built to close the
one gap nothing in this repo can test: **the relayer**.

```
chain-a ── cbdc-node ────┐
                         ├── IBC v2 ── chain-c ── ibc-go simapp (cross-implementation)
chain-b ── cbdc-node ────┘

                cosmos/ibc-relayer ── gRPC ── proof-api ── postgres
```

Findings and the full verification matrix are in
[`docs/ibc-v2-devnet-findings.md`](../../docs/ibc-v2-devnet-findings.md).

## Prerequisites

| What | How |
|---|---|
| `bin/cbdcd` | `make build` in the repo root |
| relayer binary | `git clone https://github.com/cosmos/ibc-relayer && make build` — **source-available evaluation licence, non-production** |
| `proof-api:local` image | build `programs/proof-api/Dockerfile` from `cosmos/solidity-ibc-eureka` |
| `mkclient` | `cd mkclient && go build -o ../bin/mkclient .` |
| docker, jq, grpcurl | — |

The proof API needs a C++ toolchain to build natively (`gcc-c++` on Fedora);
building it in Docker avoids that.

## Run

```sh
RELAYER_BIN=/path/to/relayer ./up.sh
```

Brings up all three chains from clean genesis, creates the three v2 paths,
generates the relayer and proof-API configs, and starts everything. Client ids
and addresses land in `paths.env`.

```sh
./transfer.sh a b 1000000000000000axrp            # cbdc-node -> cbdc-node
./transfer.sh a c 1000000000000000axrp            # cbdc-node -> simapp
./transfer.sh b c 1000000000000000ibc/<hash>      # multi-hop, voucher of a voucher
```

Teardown: `./two-chains.sh stop; ./chain-c.sh stop; pkill -x relayer;
docker rm -f proof-api ibcv2-postgres`.

## Two settings that are not optional

- **`TZ=UTC` on the relayer.** It writes packet deadlines as local wall-clock
  into a `timestamp without time zone` column, so a non-UTC host skews every
  timeout by its offset. `up.sh` sets this.
- **Relayer API on 9001, not 9000.** The proof API also binds 9000, which is
  undocumented and is the relayer's own default. Whichever starts second dies.
