//go:build unittest

package btg

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/trezor/blockbook/bchain/coins/btc"
)

func TestValidateNotaryEventHeaderIdentityAndBounds(t *testing.T) {
	event := makeEvidenceEvent(strings.Repeat("00", 32), 536200, 1, 2)
	if _, err := validateNotaryEvent(event, 2); err != nil {
		t.Fatal(err)
	}
	badHeight := event
	wrongHeight := *event.Height + 1
	badHeight.Height = &wrongHeight
	if _, err := validateNotaryEvent(badHeight, 2); err == nil {
		t.Fatal("mismatched note height was accepted")
	}
	reserved := event
	decoded, _ := hex.DecodeString(reserved.Header)
	decoded[72] = 1
	reserved.Header = hex.EncodeToString(decoded)
	firstReservedHash := sha256.Sum256(decoded)
	secondReservedHash := sha256.Sum256(firstReservedHash[:])
	reverseBytes(secondReservedHash[:])
	reserved.Hash = hex.EncodeToString(secondReservedHash[:])
	if _, err := validateNotaryEvent(reserved, 2); err != nil {
		t.Fatalf("embedded BTG reserved bytes must be preserved: %v", err)
	}
	badNonce := event
	decoded, _ = hex.DecodeString(badNonce.Header)
	decoded[108] = 9
	badNonce.Header = hex.EncodeToString(decoded)
	firstNonceHash := sha256.Sum256(decoded)
	secondNonceHash := sha256.Sum256(firstNonceHash[:])
	reverseBytes(secondNonceHash[:])
	badNonce.Hash = hex.EncodeToString(secondNonceHash[:])
	if _, err := validateNotaryEvent(badNonce, 2); err != nil {
		t.Fatalf("arbitrary BTG nonce bytes should be retained: %v", err)
	}
	badHash := event
	badHash.Hash = strings.Repeat("ff", 32)
	if _, err := validateNotaryEvent(badHash, 2); err == nil {
		t.Fatal("mismatched double-SHA256 header hash was accepted")
	}
	tooEarly := makeEvidenceEvent(strings.Repeat("00", 32), 536199, 1, 2)
	if _, err := validateNotaryEvent(tooEarly, 2); err == nil {
		t.Fatal("pre-fork note height was accepted")
	}
}

func TestNotaryResponseForkGapAndBigIntegerWeight(t *testing.T) {
	const one = "0000000000000000000000000000000000000000000000000000000000000001"
	const two = "0000000000000000000000000000000000000000000000000000000000000002"
	const three = "0000000000000000000000000000000000000000000000000000000000000003"
	cache := newNotaryCache(strings.Repeat("aa", 32), strings.Repeat("bb", 32))
	cache.snapshotHash = strings.Repeat("cc", 32)
	cache.snapshotHeight = ^uint32(0)
	cache.complete = true
	cache.records[one] = notaryRecord{Hash: one, PreviousHash: strings.Repeat("00", 32), Height: 536200, NotaryHeight: 0, EventOrder: 1}
	cache.records[two] = notaryRecord{Hash: two, PreviousHash: strings.Repeat("44", 32), Height: 536202, NotaryHeight: 1, EventOrder: 3}
	cache.records[three] = notaryRecord{Hash: three, PreviousHash: one, Height: 536201, NotaryHeight: 1, EventOrder: 2}
	b := &BGoldRPC{BitcoinRPC: &btc.BitcoinRPC{}}
	query, err := parseNotaryQuery(httptest.NewRequest(http.MethodGet, "/api/v2/notarizations?chain="+two+"&height=536201", nil))
	if err != nil {
		t.Fatal(err)
	}
	response, status := b.notaryReadyResponse(cache, query)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if got := response["lookup"].(map[string]interface{})["status"]; got != "gap" {
		t.Fatalf("gap status = %v", got)
	}
	selected := response["selectedChain"].(notaryChain)
	if selected.NoteCount != 1 || selected.HistoryComplete {
		t.Fatalf("unexpected selected fragment: %+v", selected)
	}
	query, _ = parseNotaryQuery(httptest.NewRequest(http.MethodGet, "/api/v2/notarizations?chain="+two+"&height=536203", nil))
	response, _ = b.notaryReadyResponse(cache, query)
	if got := response["lookup"].(map[string]interface{})["status"]; got != "not_found" {
		t.Fatalf("above-tip lookup status = %v", got)
	}
	query, _ = parseNotaryQuery(httptest.NewRequest(http.MethodGet, "/api/v2/notarizations?chain="+one, nil))
	response, _ = b.notaryReadyResponse(cache, query)
	notes := response["notes"].([]map[string]interface{})
	if len(notes) != 1 || notes[0]["hash"] != one {
		t.Fatalf("root note not found: %+v", notes)
	}
	if notes[0]["depth"] != uint64(1)<<32 || notes[0]["weight"] != "18446744073709551616" {
		t.Fatalf("large exact depth/weight lost: %+v", notes[0])
	}
	query, _ = parseNotaryQuery(httptest.NewRequest(http.MethodGet, "/api/v2/notarizations?chain="+three, nil))
	response, _ = b.notaryReadyResponse(cache, query)
	notes = response["notes"].([]map[string]interface{})
	if len(notes) != 2 || notes[0]["hash"] != three || notes[1]["hash"] != one {
		t.Fatalf("first-inclusion order not preserved: %+v", notes)
	}
}

func TestNotaryQueryValidation(t *testing.T) {
	for _, raw := range []string{
		"/api/v2/notarizations?height=1&hash=" + strings.Repeat("a", 64),
		"/api/v2/notarizations?chain=",
		"/api/v2/notarizations?height=nope",
		"/api/v2/notarizations?chainOffset=-1",
		"/api/v2/notarizations?hash=" + strings.Repeat("a", 64) + "&hash=" + strings.Repeat("b", 64),
		"/api/v2/notarizations?unknown=1",
	} {
		if _, err := parseNotaryQuery(httptest.NewRequest(http.MethodGet, raw, nil)); err == nil {
			t.Errorf("accepted invalid query %q", raw)
		}
	}
}

func TestNotarySourceReadinessIdentityAndSnapshot(t *testing.T) {
	const genesis = "00000008819873e925422c1ff0f99f7cc9bbb232af63a077a480a3633bee1ef6"
	tip := strings.Repeat("a1", 32)
	challenge, err := NotarynetChallengeHash("")
	if err != nil {
		t.Fatal(err)
	}
	var response notaryStatusResponse
	data, _ := json.Marshal(map[string]interface{}{"result": sourceStatus(genesis, challenge, tip, 7)})
	if err := json.Unmarshal(data, &response); err != nil {
		t.Fatal(err)
	}
	if response.Result == nil || !validNotaryStatus(response.Result, genesis, challenge) {
		t.Fatal("valid Notarynet source identity was rejected")
	}
	response.Result.Snapshot.ActiveTip = strings.Repeat("b2", 32)
	if validNotaryStatus(response.Result, genesis, challenge) {
		t.Fatal("active/indexed snapshot mismatch was accepted")
	}
	data, _ = json.Marshal(map[string]interface{}{"result": sourceStatus(genesis, strings.Repeat("00", 32), tip, 7)})
	_ = json.Unmarshal(data, &response)
	if validNotaryStatus(response.Result, genesis, challenge) {
		t.Fatal("challenge identity mismatch was accepted")
	}
}

func TestNotaryFailedPageDoesNotLeakIntoRetry(t *testing.T) {
	const genesis = "00000008819873e925422c1ff0f99f7cc9bbb232af63a077a480a3633bee1ef6"
	tip := strings.Repeat("ab", 32)
	challenge, _ := NotarynetChallengeHash("")
	first := makeEvidenceEvent(strings.Repeat("00", 32), 536200, 1, 1)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		var result interface{}
		switch request.Method {
		case "getnotarizationstatus":
			result = sourceStatus(genesis, challenge, tip, 1)
		case "getblockhash":
			result = tip
		case "getnotarizationfeed":
			events := []notaryEvent{}
			if calls.Add(1) == 1 {
				events = []notaryEvent{first, {}}
			}
			result = sourceFeed(genesis, challenge, tip, 1, events, 2, 0, true, 2)
		default:
			t.Errorf("unexpected RPC method %q", request.Method)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"result": result})
	}))
	defer server.Close()
	config, _ := json.Marshal(map[string]interface{}{
		"coin_name": "Bgold Notarynet", "coin_shortcut": "tnBTG", "network": "notarynet",
		"rpc_url": server.URL, "rpc_timeout": 2, "block_addresses_to_keep": 300,
		"mempool_workers": 1, "mempool_sub_workers": 1,
	})
	chain, err := NewBGoldRPC(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := chain.(*BGoldRPC)
	for _, want := range []int{http.StatusServiceUnavailable, http.StatusOK} {
		w := httptest.NewRecorder()
		b.serveNotarizationsAPI(w, httptest.NewRequest(http.MethodGet, "/api/v2/notarizations?hash="+first.Hash, nil))
		if w.Code != want {
			t.Fatalf("status = %d, want %d", w.Code, want)
		}
	}
	if !b.notary.complete || len(b.notary.records) != 0 || len(b.notary.childHeights) != 0 {
		t.Fatal("evidence from a rejected page survived a successful empty retry")
	}
}

func TestNotaryCacheEmptyCursorAppendAndReorg(t *testing.T) {
	const genesis = "00000008819873e925422c1ff0f99f7cc9bbb232af63a077a480a3633bee1ef6"
	const firstTip = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const appendedTip = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const reorgTip = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	challenge, _ := NotarynetChallengeHash("")
	first := makeEvidenceEvent(strings.Repeat("00", 32), 536200, 4, 3)
	second := makeEvidenceEvent(first.Hash, 536201, 5, 2)
	appended := makeEvidenceEvent(second.Hash, 536202, 7, 1)
	replacement := makeEvidenceEvent(strings.Repeat("00", 32), 536201, 7, 1)
	var feedCalls atomic.Int32
	currentTip := firstTip
	currentHeight := uint32(6)
	canonicalAtTwo := firstTip
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			ID     json.RawMessage `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		var result interface{}
		switch request.Method {
		case "getnotarizationstatus":
			result = sourceStatus(genesis, challenge, currentTip, currentHeight)
		case "getblockhash":
			result = canonicalAtTwo
		case "getnotarizationfeed":
			switch currentTip {
			case firstTip:
				if count := feedCalls.Add(1); count <= 4 {
					result = sourceFeed(genesis, challenge, currentTip, currentHeight, []notaryEvent{}, uint32(count), 0, false, 1)
				} else {
					result = sourceFeed(genesis, challenge, currentTip, currentHeight, []notaryEvent{first, first, second}, 7, 0, true, 3)
				}
			case appendedTip:
				feedCalls.Add(1)
				result = sourceFeed(genesis, challenge, currentTip, currentHeight, []notaryEvent{appended}, 8, 0, true, 1)
			default:
				feedCalls.Add(1)
				result = sourceFeed(genesis, challenge, currentTip, currentHeight, []notaryEvent{replacement}, 8, 0, true, 8)
			}
		default:
			t.Errorf("unexpected RPC method %q", request.Method)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"result": result, "error": nil, "id": request.ID})
	}))
	defer server.Close()
	config, _ := json.Marshal(map[string]interface{}{
		"coin_name": "Bgold Notarynet", "coin_shortcut": "tnBTG", "network": "notarynet",
		"rpc_url": server.URL, "rpc_timeout": 2, "block_addresses_to_keep": 300,
		"mempool_workers": 1, "mempool_sub_workers": 1,
	})
	chain, err := NewBGoldRPC(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := chain.(*BGoldRPC)
	if err := b.refreshNotaryCache(); err != nil {
		t.Fatal(err)
	}
	if b.notary.complete || b.notary.nextHeight != 4 || len(b.notary.records) != 0 {
		t.Fatalf("empty cursor page was not retained: %+v", b.notary)
	}
	if err := b.refreshNotaryCache(); err != nil {
		t.Fatal(err)
	}
	if !b.notary.complete || len(b.notary.records) != 2 {
		t.Fatalf("feed append did not complete: complete=%v records=%d", b.notary.complete, len(b.notary.records))
	}
	currentTip, currentHeight, canonicalAtTwo = appendedTip, 7, firstTip
	if err := b.refreshNotaryCache(); err != nil {
		t.Fatal(err)
	}
	if len(b.notary.records) != 3 || !b.notary.complete {
		t.Fatalf("append at verified ancestor was not retained: records=%d complete=%v", len(b.notary.records), b.notary.complete)
	}
	currentTip, canonicalAtTwo = reorgTip, reorgTip
	if err := b.refreshNotaryCache(); err != nil {
		t.Fatal(err)
	}
	if len(b.notary.records) != 1 || !b.notary.complete {
		t.Fatalf("reorg did not reset old evidence: records=%d complete=%v", len(b.notary.records), b.notary.complete)
	}
	if _, ok := b.notary.records[strings.ToLower(replacement.Hash)]; !ok {
		t.Fatal("replacement branch evidence missing after reorg")
	}
}

func makeEvidenceEvent(parent string, btgHeight, notaryHeight, confirmations uint32) notaryEvent {
	header := make([]byte, 241)
	parentBytes, _ := hex.DecodeString(parent)
	reverseBytes(parentBytes)
	copy(header[4:36], parentBytes)
	header[68] = byte(btgHeight)
	header[69] = byte(btgHeight >> 8)
	header[70] = byte(btgHeight >> 16)
	header[71] = byte(btgHeight >> 24)
	header[140] = 100
	firstHash := sha256.Sum256(header)
	secondHash := sha256.Sum256(firstHash[:])
	reverseBytes(secondHash[:])
	return notaryEvent{
		Hash: hex.EncodeToString(secondHash[:]), Status: "notarized", Height: uint32Pointer(btgHeight),
		PreviousHash: parent, Header: hex.EncodeToString(header),
		NotaryHash: strings.Repeat("11", 32), NotaryHeight: uint32Pointer(notaryHeight),
		TxID: strings.Repeat("22", 32), Vout: uint32Pointer(0), Confirmations: uint32Pointer(confirmations),
	}
}

func uint32Pointer(value uint32) *uint32 {
	return &value
}

func TestNotaryCursorRequiresScannedCoverage(t *testing.T) {
	for _, test := range []struct {
		name                                                           string
		startHeight, startOffset, nextHeight, nextOffset, scanned, tip uint32
		done, valid                                                    bool
	}{
		{"cannot skip unscanned history", 0, 0, 10001, 0, 1, 10000, true, false},
		{"bounded empty page", 0, 0, 1000, 0, 1000, 2000, false, true},
		{"same block continuation", 4, 10, 4, 11, 1, 7, false, true},
		{"regressing offset", 4, 10, 4, 9, 1, 7, false, false},
		{"complete scanned range", 3, 0, 8, 0, 5, 7, true, true},
		{"already at snapshot end", 8, 0, 8, 0, 0, 7, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := validNotaryCursor(test.startHeight, test.startOffset, test.nextHeight, test.nextOffset, test.done, test.scanned, test.tip)
			if got != test.valid {
				t.Fatalf("cursor validity = %v, want %v", got, test.valid)
			}
		})
	}
}

func sourceStatus(genesis, challenge, tip string, height uint32) map[string]interface{} {
	return map[string]interface{}{
		"api_version": 1,
		"network":     map[string]string{"chain": "notarynet", "genesis_hash": genesis, "challenge_hash": challenge},
		"status":      "ready", "validation": "intrinsic-pow", "history": "complete-active-chain-when-ready",
		"snapshot": map[string]interface{}{"active_tip": tip, "active_height": height, "indexed_tip": tip, "indexed_height": height, "synced": true},
	}
}

func sourceFeed(genesis, challenge, tip string, height uint32, events []notaryEvent, nextHeight, nextOffset uint32, done bool, scanned uint32) map[string]interface{} {
	return map[string]interface{}{
		"api_version": 1,
		"network":     map[string]string{"chain": "notarynet", "genesis_hash": genesis, "challenge_hash": challenge},
		"status":      "ready", "validation": "intrinsic-pow", "history": "complete-active-chain-when-ready",
		"snapshot": map[string]interface{}{"active_tip": tip, "active_height": height, "indexed_tip": tip, "indexed_height": height, "synced": true},
		"events":   events, "next_height": nextHeight, "next_offset": nextOffset, "done": done, "scanned_blocks": scanned,
	}
}
