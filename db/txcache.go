package db

import (
	"fmt"

	"github.com/golang/glog"
	"github.com/juju/errors"
	"github.com/trezor/blockbook/bchain"
	"github.com/trezor/blockbook/bchain/coins/eth"
	"github.com/trezor/blockbook/common"
)

// TxCache is handle to TxCacheServer
type TxCache struct {
	db        *RocksDB
	chain     bchain.BlockChain
	metrics   *common.Metrics
	is        *common.InternalState
	enabled   bool
	chainType bchain.ChainType
}

// NewTxCache creates new TxCache interface and returns its handle
func NewTxCache(db *RocksDB, chain bchain.BlockChain, metrics *common.Metrics, is *common.InternalState, enabled bool) (*TxCache, error) {
	if !enabled {
		glog.Info("txcache: disabled")
	}
	return &TxCache{
		db:        db,
		chain:     chain,
		metrics:   metrics,
		is:        is,
		enabled:   enabled,
		chainType: chain.GetChainParser().GetChainType(),
	}, nil
}

// GetTransaction returns transaction either from RocksDB or if not present from blockchain
// it the transaction is confirmed, it is stored in the RocksDB
func (c *TxCache) GetTransaction(txid string) (*bchain.Tx, int, error) {
	var tx *bchain.Tx
	var h uint32
	var err error
	if c.enabled {
		tx, h, err = c.db.GetTx(txid)
		if err != nil {
			return nil, 0, err
		}
		if tx != nil {
			// number of confirmations is not stored in cache, they change all the time
			_, bestheight, _, _ := c.is.GetSyncState()
			stale := h > bestheight
			if !stale && c.chainType == bchain.ChainBitcoinType {
				// Disconnect removes TxAddresses and cached transactions in one
				// batch, but a concurrent cache miss may race and recreate the cache
				// entry after that batch. Revalidate indexed membership on every hit
				// so an orphan below a replacement tip cannot remain observable.
				ta, err := c.db.GetTxAddresses(txid)
				if err != nil {
					return nil, 0, err
				}
				stale = ta == nil || ta.Height != h
			}
			if stale {
				// A cache entry above the durable index tip can be left by an older
				// version that cached a backend transaction before its block was
				// indexed. A missing/mismatched transaction-address record can also
				// indicate a raced disconnect. Never serve either stale form.
				if err := c.db.DeleteTx(txid); err != nil {
					return nil, 0, err
				}
				tx = nil
			} else {
				tx.Confirmations = bestheight - h + 1
				c.metrics.TxCacheEfficiency.With(common.Labels{"status": "hit"}).Inc()
				return tx, int(h), nil
			}
		}
	}
	tx, err = c.chain.GetTransaction(txid)
	if err != nil {
		return nil, 0, err
	}
	c.metrics.TxCacheEfficiency.With(common.Labels{"status": "miss"}).Inc()
	// cache only confirmed transactions
	if tx.Confirmations > 0 {
		cacheable := false
		if c.chainType == bchain.ChainBitcoinType {
			ta, err := c.db.GetTxAddresses(txid)
			if err != nil {
				return nil, 0, err
			}
			switch {
			case ta == nil:
				// The backend can be ahead of the local index. Resolve an exact
				// response height where possible, but do not persist the transaction
				// until its address record proves that the containing block was
				// durably indexed. This also prevents a pre-index reorg from leaving
				// an orphaned cache entry that disconnect cleanup cannot discover.
				h, err = c.confirmedBackendTxHeight(tx)
				if err != nil {
					return nil, 0, err
				}
				return tx, int(h), nil
			default:
				h = ta.Height
				if tx.BlockHash != "" {
					indexedHash, err := c.db.GetBlockHash(h)
					if err != nil {
						return nil, 0, err
					}
					if indexedHash != tx.BlockHash {
						h, err = c.confirmedBackendTxHeight(tx)
						if err != nil {
							return nil, 0, err
						}
						return tx, int(h), nil
					}
				}
				cacheable = true
			}
		} else if c.chainType == bchain.ChainEthereumType {
			h, err = eth.GetHeightFromTx(tx)
			if err != nil {
				return nil, 0, err
			}
			cacheable = true
		} else {
			return nil, 0, errors.New("Unknown chain type")
		}
		if c.enabled && cacheable {
			err = c.db.PutTx(tx, h, tx.Blocktime)
			// do not return caching error, only log it
			if err != nil {
				glog.Warning("PutTx ", tx.Txid, ",error ", err)
			}
		}
	} else {
		return tx, -1, nil
	}
	return tx, int(h), nil
}

func (c *TxCache) confirmedBackendTxHeight(tx *bchain.Tx) (uint32, error) {
	if tx.BlockHash != "" {
		// Older Bitcoin-like backends, including BTG Core 21.3, return
		// blockhash but may omit blockheight. The block RPC supplies both the
		// exact height and an explicit canonical-chain confirmation state.
		bi, err := c.chain.GetBlockInfo(tx.BlockHash)
		if err != nil {
			return 0, err
		}
		if bi == nil {
			return 0, fmt.Errorf("block %s not found for confirmed transaction %s", tx.BlockHash, tx.Txid)
		}
		if bi.Confirmations <= 0 {
			return 0, fmt.Errorf("block %s is not canonical for confirmed transaction %s", tx.BlockHash, tx.Txid)
		}
		if tx.BlockHeight > 0 && tx.BlockHeight != bi.Height {
			return 0, fmt.Errorf("transaction %s block height %d does not match block %s height %d", tx.Txid, tx.BlockHeight, tx.BlockHash, bi.Height)
		}
		return bi.Height, nil
	}
	if tx.BlockHeight > 0 {
		return tx.BlockHeight, nil
	}

	// Last-resort compatibility path for backends that return neither block
	// height nor hash. The inferred value is response metadata only and is
	// never persisted by the caller because the local transaction-address
	// record is absent.
	bestHeight, err := c.chain.GetBestBlockHeight()
	if err != nil {
		return 0, err
	}
	return confirmedTxHeight(bestHeight, tx.Confirmations)
}

func confirmedTxHeight(bestHeight, confirmations uint32) (uint32, error) {
	if confirmations == 0 || uint64(confirmations) > uint64(bestHeight)+1 {
		return 0, fmt.Errorf("invalid confirmations %d at best height %d", confirmations, bestHeight)
	}
	return bestHeight - confirmations + 1, nil
}
