package btg

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newChainInfoServer(t *testing.T, chain string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Method string          `json:"method"`
			ID     json.RawMessage `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode RPC request: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}

		var result interface{}
		switch request.Method {
		case "getblockchaininfo":
			result = map[string]interface{}{
				"chain": chain, "blocks": 0, "headers": 0,
				"bestblockhash": strings.Repeat("00", 32),
				"difficulty":    "1", "size_on_disk": 0,
			}
		case "getnetworkinfo":
			result = map[string]interface{}{
				"version": 210300, "subversion": "/Bitcoin Gold:0.21.3/",
				"protocolversion": 70016, "timeoffset": 0,
			}
		default:
			t.Errorf("unexpected RPC method %q", request.Method)
			http.Error(w, "unexpected method", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]interface{}{
			"result": result, "error": nil, "id": request.ID,
		}); err != nil {
			t.Errorf("encode RPC response: %v", err)
		}
	}))
}

func TestBGoldRPCInitializeEnforcesConfiguredNetwork(t *testing.T) {
	tests := []struct {
		name         string
		backendChain string
		wantErr      string
	}{
		{name: "regtest", backendChain: "regtest"},
		{name: "mainnet mismatch", backendChain: "main", wantErr: "does not match configured network"},
		{name: "testnet mismatch", backendChain: "test", wantErr: "does not match configured network"},
		{name: "unknown chain", backendChain: "signet", wantErr: "unsupported Bitcoin Gold backend chain"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newChainInfoServer(t, tt.backendChain)
			defer server.Close()
			config, err := json.Marshal(map[string]interface{}{
				"coin_name": "Bgold Regtest", "coin_shortcut": "rBTG",
				"network": "regtest", "rpc_url": server.URL, "rpc_timeout": 2,
				"block_addresses_to_keep": 300, "mempool_workers": 1,
				"mempool_sub_workers": 1,
			})
			if err != nil {
				t.Fatal(err)
			}
			chain, err := NewBGoldRPC(config, nil)
			if err != nil {
				t.Fatal(err)
			}
			err = chain.Initialize()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				if got := chain.GetNetworkName(); got != "regtest" {
					t.Fatalf("GetNetworkName() = %q, want regtest", got)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Initialize() error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}
