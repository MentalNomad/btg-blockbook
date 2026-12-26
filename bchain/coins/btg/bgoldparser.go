package btg

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"

	"github.com/martinboehm/btcd/chaincfg/chainhash"
	"github.com/martinboehm/btcd/wire"
	"github.com/martinboehm/btcutil/chaincfg"
	"github.com/trezor/blockbook/bchain"
	"github.com/trezor/blockbook/bchain/coins/btc"
	"github.com/trezor/blockbook/bchain/coins/utils"
)

const (
	// MainnetMagic is mainnet network constant
	MainnetMagic wire.BitcoinNet = 0x446d47e1
	// TestnetMagic is testnet network constant
	TestnetMagic wire.BitcoinNet = 0x456e48e2
	// NotarynetMagic identifies the default challenge in the parser registry.
	// Custom challenge identity is checked against the authenticated RPC source.
	NotarynetMagic wire.BitcoinNet = 0xbd6fd254
)

var (
	// MainNetParams are parser parameters for mainnet
	MainNetParams chaincfg.Params
	// TestNetParams are parser parameters for testnet
	TestNetParams chaincfg.Params
	// RegtestParams are the BTG-specific parser parameters for regtest. BTG
	// intentionally shares Bitcoin's regtest magic and genesis, but uses its
	// own SegWit HRP. Keep this separate from the global Bitcoin params.
	RegtestParams chaincfg.Params
	// NotarynetParams are the isolated parser parameters for Notarynet.
	NotarynetParams chaincfg.Params
)

func init() {
	MainNetParams = chaincfg.MainNetParams
	MainNetParams.Net = MainnetMagic

	// Address encoding magics
	MainNetParams.PubKeyHashAddrID = []byte{38} // base58 prefix: G
	MainNetParams.ScriptHashAddrID = []byte{23} // base58 prefix: A

	TestNetParams = chaincfg.TestNet3Params
	TestNetParams.Net = TestnetMagic

	RegtestParams = chaincfg.RegressionNetParams
	RegtestParams.Name = "btg-regtest"
	RegtestParams.PubKeyHashAddrID = append([]byte(nil), TestNetParams.PubKeyHashAddrID...)
	RegtestParams.ScriptHashAddrID = append([]byte(nil), TestNetParams.ScriptHashAddrID...)

	// Human-readable part for Bech32 encoded segwit addresses, as defined in
	// BIP 173.
	// see https://github.com/satoshilabs/slips/blob/master/slip-0173.md
	MainNetParams.Bech32HRPSegwit = "btg"
	TestNetParams.Bech32HRPSegwit = "tbtg"
	RegtestParams.Bech32HRPSegwit = "btgrt"

	NotarynetParams = chaincfg.TestNet3Params
	NotarynetParams.Name = "notarynet"
	NotarynetParams.Net = NotarynetMagic
	NotarynetParams.PubKeyHashAddrID = []byte{111}
	NotarynetParams.ScriptHashAddrID = []byte{196}
	NotarynetParams.Bech32HRPSegwit = "tnbtg"
	NotarynetParams.HDPrivateKeyID = [4]byte{0x04, 0x35, 0x83, 0x94}
	NotarynetParams.HDPublicKeyID = [4]byte{0x04, 0x35, 0x87, 0xcf}
	NotarynetParams.DNSSeeds = nil
	NotarynetParams.GenesisHash, _ = chainhash.NewHashFromStr("00000008819873e925422c1ff0f99f7cc9bbb232af63a077a480a3633bee1ef6")
}

// BGoldParser handle
type BGoldParser struct {
	*btc.BitcoinLikeParser
}

// NewBGoldParser returns new BGoldParser instance
func NewBGoldParser(params *chaincfg.Params, c *btc.Configuration) *BGoldParser {
	p := &BGoldParser{BitcoinLikeParser: btc.NewBitcoinLikeParser(params, c)}
	p.VSizeSupport = true
	return p
}

// GetChainParams contains network parameters for the main Bitcoin Cash network,
// the regression test Bitcoin Cash network, the test Bitcoin Cash network and
// the simulation test Bitcoin Cash network, in this order
func GetChainParams(chain string) *chaincfg.Params {
	if !chaincfg.IsRegistered(&MainNetParams) {
		err := chaincfg.Register(&MainNetParams)
		if err == nil {
			err = chaincfg.Register(&TestNetParams)
		}
		if err == nil {
			err = chaincfg.Register(&RegtestParams)
		}
		if err == nil {
			err = chaincfg.Register(&NotarynetParams)
		}
		if err != nil {
			panic(err)
		}
	}
	switch chain {
	case "test":
		return &TestNetParams
	case "regtest":
		return &RegtestParams
	case "notarynet":
		return &NotarynetParams
	case "testnet3":
		return &TestNetParams
	default:
		return &MainNetParams
	}
}

// NotarynetChallengeHash returns SHA256d of the CompactSize-prefixed script
// vector used by Core's signet challenge serialization.
func NotarynetChallengeHash(challengeHex string) (string, error) {
	if challengeHex == "" {
		challengeHex = "51"
	}
	script, err := hex.DecodeString(challengeHex)
	if err != nil || len(script) > 10000 {
		return "", fmt.Errorf("invalid notarynet challenge script")
	}
	encoded := make([]byte, 0, len(script)+3)
	switch n := len(script); {
	case n < 253:
		encoded = append(encoded, byte(n))
	case n <= 0xffff:
		encoded = append(encoded, 253, byte(n), byte(n>>8))
	default:
		encoded = append(encoded, 254, byte(n), byte(n>>8), byte(n>>16), byte(n>>24))
	}
	encoded = append(encoded, script...)
	first := sha256.Sum256(encoded)
	second := sha256.Sum256(first[:])
	// Core hash display order reverses the raw digest.
	for i, j := 0, len(second)-1; i < j; i, j = i+1, j-1 {
		second[i], second[j] = second[j], second[i]
	}
	return hex.EncodeToString(second[:]), nil
}

// headerFixedLength is the length of fixed fields of a block (i.e. without solution)
// see https://github.com/BTCGPU/BTCGPU/wiki/Technical-Spec#block-header
const headerFixedLength = 44 + (chainhash.HashSize * 3)
const prevHashOffset = 4
const timestampOffset = 100
const timestampLength = 4

// ParseBlock parses raw block to our Block struct
func (p *BGoldParser) ParseBlock(b []byte) (*bchain.Block, error) {
	if p.Params.Name == "notarynet" {
		if err := validateNotarynetBlockHeader(b); err != nil {
			return nil, err
		}
	}
	r := bytes.NewReader(b)
	prev, err := readPrevBlockHash(r)
	if err != nil {
		return nil, err
	}

	time, err := getTimestampAndSkipHeader(r, 0)
	if err != nil {
		return nil, err
	}

	w := wire.MsgBlock{}
	err = utils.DecodeTransactions(r, 0, wire.WitnessEncoding, &w)
	if err != nil {
		return nil, err
	}
	if r.Len() != 0 {
		return nil, fmt.Errorf("unexpected trailing block data: %d bytes", r.Len())
	}

	txs := make([]bchain.Tx, len(w.Transactions))
	for ti, t := range w.Transactions {
		txs[ti] = p.TxFromMsgTx(t, false)
	}

	return &bchain.Block{
		BlockHeader: bchain.BlockHeader{
			Prev: prev, // needed for fork detection when parsing raw blocks
			Size: len(b),
			Time: time,
		},
		Txs: txs,
	}, nil
}

func validateNotarynetBlockHeader(block []byte) error {
	if len(block) < headerFixedLength+1 {
		return fmt.Errorf("truncated notarynet block header")
	}
	height := binary.LittleEndian.Uint32(block[68:72])
	if height == 0 {
		return nil
	}
	if block[headerFixedLength] != 0 {
		return fmt.Errorf("notarynet header solution length must be zero")
	}
	for _, value := range block[72:100] {
		if value != 0 {
			return fmt.Errorf("notarynet reserved header bytes must be zero")
		}
	}
	for _, value := range block[108:140] {
		if value != 0 {
			return fmt.Errorf("notarynet header nonce must be zero")
		}
	}
	return nil
}

func readPrevBlockHash(r io.ReadSeeker) (string, error) {
	// Read prev hash directly so fork detection still works with raw parsing.
	if _, err := r.Seek(prevHashOffset, io.SeekStart); err != nil {
		// Return the seek error when the header layout can't be accessed.
		return "", err
	}
	var prevHash chainhash.Hash
	if _, err := io.ReadFull(r, prevHash[:]); err != nil {
		// Return read errors for truncated or malformed headers.
		return "", err
	}
	// Return the canonical display string for comparison in sync logic.
	return prevHash.String(), nil
}

func getTimestampAndSkipHeader(r io.ReadSeeker, pver uint32) (int64, error) {
	_, err := r.Seek(timestampOffset, io.SeekStart)
	if err != nil {
		return 0, err
	}

	buf := make([]byte, timestampLength)
	if _, err = io.ReadFull(r, buf); err != nil {
		return 0, err
	}
	time := binary.LittleEndian.Uint32(buf)

	_, err = r.Seek(headerFixedLength-timestampOffset-timestampLength, io.SeekCurrent)
	if err != nil {
		return 0, err
	}

	size, err := wire.ReadVarInt(r, pver)
	if err != nil {
		return 0, err
	}

	position, err := r.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, err
	}
	end, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}
	if _, err = r.Seek(position, io.SeekStart); err != nil {
		return 0, err
	}
	remaining := end - position
	if remaining < 0 || size > uint64(remaining) {
		return 0, fmt.Errorf("equihash solution length %d exceeds remaining block data %d", size, remaining)
	}
	if _, err = r.Seek(int64(size), io.SeekCurrent); err != nil {
		return 0, err
	}

	return int64(time), nil
}
