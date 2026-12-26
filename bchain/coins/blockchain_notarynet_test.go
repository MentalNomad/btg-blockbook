//go:build unittest

package coins

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/trezor/blockbook/bchain"
)

type chainWithNotarizations struct{ bchain.BlockChain }

func (*chainWithNotarizations) NotarizationAPIHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})
}

func (*chainWithNotarizations) NotarynetNetworkLinks() map[string]string {
	return map[string]string{"Testnet3": "/testnet3/"}
}

func TestMetricsWrapperPreservesNotarynetCapabilities(t *testing.T) {
	wrapped := &blockChainWithMetrics{b: &chainWithNotarizations{}}
	handler := wrapped.NotarizationAPIHandler()
	if handler == nil {
		t.Fatal("metrics wrapper hid the notarization API")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/notarizations", nil))
	if response.Code != http.StatusAccepted || wrapped.NotarynetNetworkLinks()["Testnet3"] != "/testnet3/" {
		t.Fatal("metrics wrapper failed to forward notarynet capabilities")
	}
	ordinary := &blockChainWithMetrics{}
	if ordinary.NotarizationAPIHandler() != nil || ordinary.NotarynetNetworkLinks() != nil {
		t.Fatal("ordinary chains unexpectedly expose notarynet capabilities")
	}
}
