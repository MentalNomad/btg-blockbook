package btg

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/golang/glog"
	"github.com/trezor/blockbook/bchain"
	"github.com/trezor/blockbook/bchain/coins/btc"
)

// BGoldRPC is an interface to JSON-RPC bitcoind service.
type BGoldRPC struct {
	*btc.BitcoinRPC
	notaryMu sync.Mutex
	notary   *notaryEvidenceCache
}

// NotarizationAPIHandler exposes the bounded, read-only view only on Notarynet.
func (b *BGoldRPC) NotarizationAPIHandler() http.Handler {
	if b.ChainConfig.Network != "notarynet" {
		return nil
	}
	return http.HandlerFunc(b.serveNotarizationsAPI)
}

// NotarynetNetworkLinks returns operator-configured sibling network paths.
func (b *BGoldRPC) NotarynetNetworkLinks() map[string]string {
	links := make(map[string]string, len(b.ChainConfig.NotarynetLinks))
	for label, path := range b.ChainConfig.NotarynetLinks {
		links[label] = path
	}
	return links
}

// NewBGoldRPC returns new BGoldRPC instance.
func NewBGoldRPC(config json.RawMessage, pushHandler func(bchain.NotificationType)) (bchain.BlockChain, error) {
	b, err := btc.NewBitcoinRPC(config, pushHandler)
	if err != nil {
		return nil, err
	}

	s := &BGoldRPC{
		BitcoinRPC: b.(*btc.BitcoinRPC),
	}

	return s, nil
}

// Initialize initializes BGoldRPC instance.
func (b *BGoldRPC) Initialize() error {
	ci, err := b.GetChainInfo()
	if err != nil {
		return err
	}
	chainName := ci.Chain
	switch chainName {
	case "main", "test", "regtest", "notarynet":
	default:
		return fmt.Errorf("unsupported Bitcoin Gold backend chain %q", chainName)
	}
	expected := b.ChainConfig.Network
	if expected == "testnet3" {
		expected = "test"
	}
	if expected != "" && expected != chainName {
		return fmt.Errorf("Bitcoin Gold backend chain %q does not match configured network %q", chainName, expected)
	}

	params := GetChainParams(chainName)
	if chainName == "notarynet" {
		if err := b.verifyNotarynetIdentity(); err != nil {
			return err
		}
	}

	// always create parser
	b.Parser = NewBGoldParser(params, b.ChainConfig)

	// parameters for getInfo request
	if chainName == "notarynet" {
		b.Testnet = true
		b.Network = "notarynet"
	} else if params.Net == MainnetMagic {
		b.Testnet = false
		b.Network = "livenet"
	} else {
		b.Testnet = true
		if chainName == "regtest" {
			b.Network = "regtest"
		} else {
			b.Network = "testnet"
		}
	}

	glog.Info("rpc: block chain ", params.Name)

	return nil
}

type notaryIdentityResponse struct {
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Result struct {
		Network struct {
			Chain         string `json:"chain"`
			GenesisHash   string `json:"genesis_hash"`
			ChallengeHash string `json:"challenge_hash"`
		} `json:"network"`
	} `json:"result"`
}

func (b *BGoldRPC) verifyNotarynetIdentity() error {
	const wantGenesis = "00000008819873e925422c1ff0f99f7cc9bbb232af63a077a480a3633bee1ef6"
	genesis, err := b.GetBlockHash(0)
	if err != nil || !strings.EqualFold(genesis, wantGenesis) {
		return fmt.Errorf("notarynet backend genesis identity mismatch")
	}
	wantChallenge, err := NotarynetChallengeHash(b.ChainConfig.NotarynetChallenge)
	if err != nil {
		return err
	}
	var response notaryIdentityResponse
	if err := b.Call(&notaryRPCRequest{Method: "getnotarizationstatus", Params: []interface{}{}}, &response); err != nil {
		return fmt.Errorf("notarynet evidence status unavailable")
	}
	if response.Error != nil {
		return fmt.Errorf("notarynet evidence status unavailable")
	}
	identity := response.Result.Network
	if identity.Chain != "notarynet" || !strings.EqualFold(identity.GenesisHash, wantGenesis) || !strings.EqualFold(identity.ChallengeHash, wantChallenge) {
		return fmt.Errorf("notarynet evidence identity mismatch")
	}
	return nil
}
