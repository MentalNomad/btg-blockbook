//go:build unittest

package db

import (
	stdErrors "errors"
	"strings"
	"testing"

	"github.com/trezor/blockbook/bchain"
	"github.com/trezor/blockbook/tests/dbtestdata"
)

type txCacheTestChain struct {
	bchain.BlockChain
	parser              bchain.BlockChainParser
	tx                  *bchain.Tx
	txErr               error
	blockInfo           *bchain.BlockInfo
	blockInfoErr        error
	bestHeight          uint32
	bestHeightErr       error
	getTransactionCalls int
	getBlockInfoCalls   int
}

func (c *txCacheTestChain) GetChainParser() bchain.BlockChainParser { return c.parser }

func (c *txCacheTestChain) GetTransaction(string) (*bchain.Tx, error) {
	c.getTransactionCalls++
	if c.tx == nil {
		return nil, c.txErr
	}
	tx := *c.tx
	return &tx, c.txErr
}

func (c *txCacheTestChain) GetBlockInfo(string) (*bchain.BlockInfo, error) {
	c.getBlockInfoCalls++
	return c.blockInfo, c.blockInfoErr
}

func (c *txCacheTestChain) GetBestBlockHeight() (uint32, error) {
	return c.bestHeight, c.bestHeightErr
}

func newTxCacheTest(t *testing.T) (*RocksDB, *TxCache, *txCacheTestChain) {
	t.Helper()
	parser := &testBitcoinParser{BitcoinParser: bitcoinTestnetParser()}
	d := setupRocksDB(t, parser)
	chain := &txCacheTestChain{parser: parser}
	cache, err := NewTxCache(d, chain, getTestMetrics(t), d.is, true)
	if err != nil {
		closeAndDestroyRocksDB(t, d)
		t.Fatal(err)
	}
	return d, cache, chain
}

func TestConfirmedTxHeight(t *testing.T) {
	tests := []struct {
		name          string
		bestHeight    uint32
		confirmations uint32
		want          uint32
		wantErr       bool
	}{
		{name: "tip", bestHeight: 2114, confirmations: 1, want: 2114},
		{name: "older block", bestHeight: 2114, confirmations: 2, want: 2113},
		{name: "genesis", bestHeight: 2114, confirmations: 2115, want: 0},
		{name: "unconfirmed", bestHeight: 2114, confirmations: 0, wantErr: true},
		{name: "beyond genesis", bestHeight: 2114, confirmations: 2116, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := confirmedTxHeight(tt.bestHeight, tt.confirmations)
			if (err != nil) != tt.wantErr {
				t.Fatalf("confirmedTxHeight() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("confirmedTxHeight() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestTxCacheDoesNotPersistTransactionAheadOfIndex(t *testing.T) {
	d, cache, chain := newTxCacheTest(t)
	defer closeAndDestroyRocksDB(t, d)

	txid := strings.Repeat("11", 32)
	blockHash := strings.Repeat("aa", 32)
	chain.tx = &bchain.Tx{Txid: txid, BlockHash: blockHash, Confirmations: 2}
	chain.blockInfo = &bchain.BlockInfo{BlockHeader: bchain.BlockHeader{
		Hash: blockHash, Height: 10, Confirmations: 2,
	}}

	tx, height, err := cache.GetTransaction(txid)
	if err != nil {
		t.Fatal(err)
	}
	if tx.Txid != txid || height != 10 {
		t.Fatalf("GetTransaction() = tx %s height %d, want %s at 10", tx.Txid, height, txid)
	}
	cached, _, err := d.GetTx(txid)
	if err != nil {
		t.Fatal(err)
	}
	if cached != nil {
		t.Fatal("transaction ahead of the index was persisted in the cache")
	}

	// A reorg before indexing must be observed on the next request rather than
	// hidden by the first response in the persistent cache.
	chain.blockInfo.Confirmations = -1
	if _, _, err := cache.GetTransaction(txid); err == nil || !strings.Contains(err.Error(), "not canonical") {
		t.Fatalf("GetTransaction() after pre-index reorg error = %v, want non-canonical error", err)
	}
	if chain.getTransactionCalls != 2 {
		t.Fatalf("backend transaction calls = %d, want 2", chain.getTransactionCalls)
	}
}

func TestTxCacheRejectsInvalidContainingBlockResults(t *testing.T) {
	backendErr := stdErrors.New("backend block failure")
	tests := []struct {
		name      string
		blockInfo *bchain.BlockInfo
		blockErr  error
		want      string
	}{
		{name: "nil", want: "not found"},
		{name: "error", blockErr: backendErr, want: backendErr.Error()},
		{name: "orphan", blockInfo: &bchain.BlockInfo{BlockHeader: bchain.BlockHeader{Height: 10, Confirmations: 0}}, want: "not canonical"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, cache, chain := newTxCacheTest(t)
			defer closeAndDestroyRocksDB(t, d)
			txid := strings.Repeat("22", 32)
			chain.tx = &bchain.Tx{Txid: txid, BlockHash: strings.Repeat("bb", 32), Confirmations: 1}
			chain.blockInfo = tt.blockInfo
			chain.blockInfoErr = tt.blockErr
			if _, _, err := cache.GetTransaction(txid); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("GetTransaction() error = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestTxCachePurgesEntryAboveIndexedTip(t *testing.T) {
	d, cache, chain := newTxCacheTest(t)
	defer closeAndDestroyRocksDB(t, d)

	block := dbtestdata.GetTestBitcoinTypeBlock1(d.chainParser)
	cachedTx := block.Txs[0]
	if err := d.PutTx(&cachedTx, 2, cachedTx.Blocktime); err != nil {
		t.Fatal(err)
	}
	d.is.UpdateBestHeight(1)
	chain.tx = &bchain.Tx{Txid: cachedTx.Txid}

	tx, height, err := cache.GetTransaction(cachedTx.Txid)
	if err != nil {
		t.Fatal(err)
	}
	if tx.Txid != cachedTx.Txid || height != -1 {
		t.Fatalf("GetTransaction() = tx %s height %d, want backend unconfirmed tx at -1", tx.Txid, height)
	}
	stale, _, err := d.GetTx(cachedTx.Txid)
	if err != nil {
		t.Fatal(err)
	}
	if stale != nil {
		t.Fatal("cache entry above indexed tip was not deleted")
	}
}

func TestTxCachePurgesOrphanedEntryBelowReplacementTip(t *testing.T) {
	d, cache, chain := newTxCacheTest(t)
	defer closeAndDestroyRocksDB(t, d)

	block := dbtestdata.GetTestBitcoinTypeBlock1(d.chainParser)
	orphanedTx := block.Txs[0]
	if err := d.PutTx(&orphanedTx, 1, orphanedTx.Blocktime); err != nil {
		t.Fatal(err)
	}
	// Model a replacement branch already beyond the orphan's height. There is
	// deliberately no matching TxAddresses record on the replacement branch.
	d.is.UpdateBestHeight(2)
	chain.tx = &bchain.Tx{Txid: orphanedTx.Txid}

	tx, height, err := cache.GetTransaction(orphanedTx.Txid)
	if err != nil {
		t.Fatal(err)
	}
	if tx.Txid != orphanedTx.Txid || height != -1 {
		t.Fatalf("GetTransaction() = tx %s height %d, want backend unconfirmed tx at -1", tx.Txid, height)
	}
	stale, _, err := d.GetTx(orphanedTx.Txid)
	if err != nil {
		t.Fatal(err)
	}
	if stale != nil {
		t.Fatal("orphaned cache entry below replacement tip was not deleted")
	}
}

func TestTxCachePersistsOnlyDurablyIndexedCanonicalTransaction(t *testing.T) {
	d, cache, chain := newTxCacheTest(t)
	defer closeAndDestroyRocksDB(t, d)

	block := dbtestdata.GetTestBitcoinTypeBlock1(d.chainParser)
	if err := d.ConnectBlock(block); err != nil {
		t.Fatal(err)
	}
	tx := block.Txs[0]
	tx.BlockHash = block.Hash
	tx.BlockHeight = block.Height
	tx.Confirmations = 1
	chain.tx = &tx

	got, height, err := cache.GetTransaction(tx.Txid)
	if err != nil {
		t.Fatal(err)
	}
	if got.Txid != tx.Txid || height != int(block.Height) {
		t.Fatalf("GetTransaction() = tx %s height %d, want %s at %d", got.Txid, height, tx.Txid, block.Height)
	}
	persisted, persistedHeight, err := d.GetTx(tx.Txid)
	if err != nil {
		t.Fatal(err)
	}
	if persisted == nil || persistedHeight != block.Height {
		t.Fatalf("durably indexed canonical transaction was not cached at %d", block.Height)
	}
}
