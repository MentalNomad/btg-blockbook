package btg

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	notaryPageLimit          = 50
	notaryMaxPagesPerRefresh = 4
	notaryMaxRecords         = 100000
	notaryMaxCursorOffset    = 1000000
)

var (
	hashPattern       = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	errNotaryCacheMax = errors.New("notary evidence cache limit reached; the evidence graph is incomplete")
)

type notaryEvidenceCache struct {
	identityGenesis   string
	identityChallenge string
	snapshotHash      string
	snapshotHeight    uint32
	nextHeight        uint32
	nextOffset        uint32
	nextOrder         uint64
	complete          bool
	records           map[string]notaryRecord
	childHeights      map[string]uint64
}

type notaryRecord struct {
	Hash         string
	PreviousHash string
	Height       uint32
	NotaryHash   string
	NotaryHeight uint32
	TxID         string
	Vout         uint32
	Header       string
	EventOrder   uint64
}

type notaryRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type notaryNetworkIdentity struct {
	Chain         string `json:"chain"`
	GenesisHash   string `json:"genesis_hash"`
	ChallengeHash string `json:"challenge_hash"`
}

type notarySnapshot struct {
	ActiveTip     string  `json:"active_tip"`
	ActiveHeight  *uint32 `json:"active_height"`
	IndexedTip    string  `json:"indexed_tip"`
	IndexedHeight *uint32 `json:"indexed_height"`
	Synced        *bool   `json:"synced"`
}

type notaryStatusResult struct {
	APIVersion int                   `json:"api_version"`
	Network    notaryNetworkIdentity `json:"network"`
	Status     string                `json:"status"`
	Snapshot   notarySnapshot        `json:"snapshot"`
	Validation string                `json:"validation"`
	History    string                `json:"history"`
}

type notaryStatusResponse struct {
	Error  *notaryRPCError     `json:"error"`
	Result *notaryStatusResult `json:"result"`
}

type notaryEvent struct {
	Hash          string  `json:"btg_block_hash"`
	Status        string  `json:"status"`
	Height        *uint32 `json:"btg_height"`
	PreviousHash  string  `json:"btg_previous_hash"`
	Header        string  `json:"header"`
	NotaryHash    string  `json:"notary_block_hash"`
	NotaryHeight  *uint32 `json:"notary_height"`
	TxID          string  `json:"txid"`
	Vout          *uint32 `json:"vout"`
	Confirmations *uint32 `json:"confirmations"`
}

type notaryFeedResult struct {
	APIVersion    int                   `json:"api_version"`
	Network       notaryNetworkIdentity `json:"network"`
	Status        string                `json:"status"`
	Snapshot      notarySnapshot        `json:"snapshot"`
	Validation    string                `json:"validation"`
	History       string                `json:"history"`
	Events        []notaryEvent         `json:"events"`
	NextHeight    *uint32               `json:"next_height"`
	NextOffset    *uint32               `json:"next_offset"`
	ScannedBlocks *uint32               `json:"scanned_blocks"`
	Done          *bool                 `json:"done"`
}

type notaryFeedResponse struct {
	Error  *notaryRPCError   `json:"error"`
	Result *notaryFeedResult `json:"result"`
}

type notaryRPCRequest struct {
	Method string        `json:"method"`
	Params []interface{} `json:"params"`
}

// serveNotarizationsAPI serves the source-backed read-only API. The bundled
// HTML page is owned by server templates so it shares normal explorer chrome.
func (b *BGoldRPC) serveNotarizationsAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, status, err := b.notarizationsJSON(r)
	if err != nil {
		status = http.StatusServiceUnavailable
		if errors.Is(err, errNotaryCacheMax) {
			body = map[string]interface{}{"error": err.Error()}
		} else {
			body = map[string]interface{}{"error": "notarization evidence is temporarily unavailable"}
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (b *BGoldRPC) notarizationsJSON(r *http.Request) (interface{}, int, error) {
	query, err := parseNotaryQuery(r)
	if err != nil {
		return map[string]interface{}{"error": err.Error()}, http.StatusBadRequest, nil
	}
	b.notaryMu.Lock()
	defer b.notaryMu.Unlock()
	if err := b.refreshNotaryCache(); err != nil {
		return nil, 0, err
	}
	cache := b.notary
	if !cache.complete {
		return notarySyncingResponse(cache), http.StatusOK, nil
	}
	response, status := b.notaryReadyResponse(cache, query)
	return response, status, nil
}

func (b *BGoldRPC) refreshNotaryCache() error {
	var statusResponse notaryStatusResponse
	if err := b.Call(&notaryRPCRequest{Method: "getnotarizationstatus", Params: []interface{}{}}, &statusResponse); err != nil || statusResponse.Error != nil || statusResponse.Result == nil {
		b.notary = nil
		return errors.New("notary status unavailable")
	}
	status := statusResponse.Result
	wantChallenge, err := NotarynetChallengeHash(b.ChainConfig.NotarynetChallenge)
	if err != nil {
		b.notary = nil
		return err
	}
	wantGenesis := strings.ToLower(GetChainParams("notarynet").GenesisHash.String())
	if !validNotaryStatus(status, wantGenesis, wantChallenge) {
		b.notary = nil
		return errors.New("notary identity or readiness mismatch")
	}
	identityGenesis := strings.ToLower(status.Network.GenesisHash)
	identityChallenge := strings.ToLower(status.Network.ChallengeHash)
	cache := b.notary
	if cache == nil || cache.identityGenesis != identityGenesis || cache.identityChallenge != identityChallenge {
		cache = newNotaryCache(identityGenesis, identityChallenge)
		b.notary = cache
	}
	newTip := strings.ToLower(status.Snapshot.IndexedTip)
	newHeight := *status.Snapshot.IndexedHeight
	if cache.snapshotHash != "" {
		if newHeight < cache.snapshotHeight {
			cache.resetEvidence()
		} else {
			oldHash, err := b.GetBlockHash(cache.snapshotHeight)
			if err != nil {
				return errors.New("evidence snapshot ancestry unavailable")
			}
			if !strings.EqualFold(oldHash, cache.snapshotHash) {
				cache.resetEvidence()
			}
		}
	}
	if cache.complete && cache.snapshotHash == newTip && cache.snapshotHeight == newHeight {
		return nil
	}
	if cache.snapshotHash != "" && cache.snapshotHash != newTip {
		cache.complete = false
	}
	cache.snapshotHash = newTip
	cache.snapshotHeight = newHeight

	for page := 0; page < notaryMaxPagesPerRefresh && !cache.complete; page++ {
		params := []interface{}{cache.nextHeight, cache.nextOffset, 100, cache.snapshotHash}
		var response notaryFeedResponse
		if err := b.Call(&notaryRPCRequest{Method: "getnotarizationfeed", Params: params}, &response); err != nil || response.Error != nil || response.Result == nil {
			return errors.New("evidence feed unavailable")
		}
		feed := response.Result
		if !validNotaryFeed(feed, status) {
			return errors.New("evidence feed schema or snapshot mismatch")
		}
		nextHeight, nextOffset := *feed.NextHeight, *feed.NextOffset
		if !validNotaryCursor(cache.nextHeight, cache.nextOffset, nextHeight, nextOffset, *feed.Done, *feed.ScannedBlocks, cache.snapshotHeight) {
			return errors.New("invalid evidence feed cursor")
		}
		if err := cache.appendEvents(feed.Events, *feed.ScannedBlocks); err != nil {
			// Discard a partially validated page. Keep a full cache at the
			// explicit size limit until a reorg invalidates its snapshot.
			if !errors.Is(err, errNotaryCacheMax) {
				cache.resetEvidence()
			}
			return err
		}
		cache.nextHeight = nextHeight
		cache.nextOffset = nextOffset
		cache.complete = *feed.Done
	}
	return nil
}

func (cache *notaryEvidenceCache) appendEvents(events []notaryEvent, scannedBlocks uint32) error {
	previousHeight := cache.nextHeight
	for _, event := range events {
		if event.Status != "notarized" {
			return errors.New("unsupported notarization event status")
		}
		record, err := validateNotaryEvent(event, cache.snapshotHeight)
		if err != nil {
			return err
		}
		if record.NotaryHeight < previousHeight || uint64(record.NotaryHeight) >= uint64(cache.nextHeight)+uint64(scannedBlocks) {
			return errors.New("notarization event is outside its ordered feed page")
		}
		previousHeight = record.NotaryHeight
		if existing, ok := cache.records[record.Hash]; ok {
			record.EventOrder = existing.EventOrder
			if existing != record {
				return errors.New("duplicate evidence record mismatch")
			}
			continue
		}
		if len(cache.records) >= notaryMaxRecords {
			return errNotaryCacheMax
		}
		if parent, ok := cache.records[record.PreviousHash]; ok && uint64(parent.Height)+1 != uint64(record.Height) {
			return errors.New("notarized BTG child height mismatch")
		}
		if expectedChildHeight, ok := cache.childHeights[record.Hash]; ok && expectedChildHeight != uint64(record.Height)+1 {
			return errors.New("notarized BTG child height mismatch")
		}
		if expectedChildHeight, ok := cache.childHeights[record.PreviousHash]; ok && expectedChildHeight != uint64(record.Height) {
			return errors.New("notarized BTG sibling height mismatch")
		}
		cache.childHeights[record.PreviousHash] = uint64(record.Height)
		cache.nextOrder++
		record.EventOrder = cache.nextOrder
		cache.records[record.Hash] = record
	}
	return nil
}

func newNotaryCache(genesis, challenge string) *notaryEvidenceCache {
	return &notaryEvidenceCache{
		identityGenesis:   genesis,
		identityChallenge: challenge,
		records:           make(map[string]notaryRecord),
		childHeights:      make(map[string]uint64),
	}
}

func (c *notaryEvidenceCache) resetEvidence() {
	c.snapshotHash = ""
	c.snapshotHeight = 0
	c.nextHeight = 0
	c.nextOffset = 0
	c.nextOrder = 0
	c.complete = false
	c.records = make(map[string]notaryRecord)
	c.childHeights = make(map[string]uint64)
}

func validNotaryStatus(status *notaryStatusResult, genesis, challenge string) bool {
	if status.APIVersion != 1 || status.Status != "ready" || status.Validation != "intrinsic-pow" || status.History != "complete-active-chain-when-ready" {
		return false
	}
	if status.Network.Chain != "notarynet" || !strings.EqualFold(status.Network.GenesisHash, genesis) || !strings.EqualFold(status.Network.ChallengeHash, challenge) {
		return false
	}
	if !validNotarySnapshot(status.Snapshot) || !*status.Snapshot.Synced {
		return false
	}
	return strings.EqualFold(status.Snapshot.ActiveTip, status.Snapshot.IndexedTip) && *status.Snapshot.ActiveHeight == *status.Snapshot.IndexedHeight
}

func validNotaryFeed(feed *notaryFeedResult, status *notaryStatusResult) bool {
	if feed.APIVersion != 1 || feed.Status != "ready" || feed.Validation != "intrinsic-pow" || feed.History != "complete-active-chain-when-ready" || feed.Events == nil ||
		len(feed.Events) > 100 || feed.NextHeight == nil || feed.NextOffset == nil || feed.ScannedBlocks == nil || feed.Done == nil {
		return false
	}
	if feed.Network.Chain != status.Network.Chain || !strings.EqualFold(feed.Network.GenesisHash, status.Network.GenesisHash) || !strings.EqualFold(feed.Network.ChallengeHash, status.Network.ChallengeHash) {
		return false
	}
	if !validNotarySnapshot(feed.Snapshot) || !*feed.Snapshot.Synced {
		return false
	}
	return strings.EqualFold(feed.Snapshot.ActiveTip, feed.Snapshot.IndexedTip) &&
		*feed.Snapshot.ActiveHeight == *feed.Snapshot.IndexedHeight &&
		strings.EqualFold(feed.Snapshot.IndexedTip, status.Snapshot.IndexedTip) &&
		*feed.Snapshot.IndexedHeight == *status.Snapshot.IndexedHeight
}

func validNotarySnapshot(snapshot notarySnapshot) bool {
	return snapshot.ActiveHeight != nil && snapshot.IndexedHeight != nil && snapshot.Synced != nil &&
		hashPattern.MatchString(snapshot.ActiveTip) && hashPattern.MatchString(snapshot.IndexedTip)
}

func validNotaryCursor(currentHeight, currentOffset, nextHeight, nextOffset uint32, done bool, scannedBlocks uint32, snapshotHeight uint32) bool {
	tipCursorHeight := uint64(snapshotHeight) + 1
	if scannedBlocks > 1000 || nextOffset > notaryMaxCursorOffset || uint64(nextHeight) > tipCursorHeight || nextHeight < currentHeight {
		return false
	}
	expectedScans := uint64(nextHeight) - uint64(currentHeight)
	if nextOffset > 0 {
		expectedScans++
	}
	if uint64(scannedBlocks) != expectedScans {
		return false
	}
	advanced := nextHeight > currentHeight || (nextHeight == currentHeight && nextOffset > currentOffset)
	if done {
		return uint64(nextHeight) == tipCursorHeight && nextOffset == 0 && (advanced || scannedBlocks == 0 && currentOffset == 0)
	}
	return advanced && nextHeight <= snapshotHeight
}

func validateNotaryEvent(event notaryEvent, snapshotHeight uint32) (notaryRecord, error) {
	if event.Height == nil || event.NotaryHeight == nil || event.Vout == nil || event.Confirmations == nil {
		return notaryRecord{}, errors.New("missing notarization event fields")
	}
	if !hashPattern.MatchString(event.Hash) || !hashPattern.MatchString(event.PreviousHash) || !hashPattern.MatchString(event.NotaryHash) || !hashPattern.MatchString(event.TxID) {
		return notaryRecord{}, errors.New("invalid notarization event hashes")
	}
	if *event.Height < 536200 || *event.NotaryHeight > snapshotHeight || uint64(*event.Confirmations) != uint64(snapshotHeight)-uint64(*event.NotaryHeight)+1 {
		return notaryRecord{}, errors.New("invalid notarization event heights or confirmations")
	}
	header, err := hex.DecodeString(event.Header)
	if err != nil || len(header) != 241 || header[140] != 100 {
		return notaryRecord{}, errors.New("invalid notarized BTG header framing")
	}
	headerHeight := uint32(header[68]) | uint32(header[69])<<8 | uint32(header[70])<<16 | uint32(header[71])<<24
	if headerHeight != *event.Height {
		return notaryRecord{}, errors.New("notarized BTG header height mismatch")
	}
	var parent [32]byte
	copy(parent[:], header[4:36])
	reverseBytes(parent[:])
	if hex.EncodeToString(parent[:]) != strings.ToLower(event.PreviousHash) {
		return notaryRecord{}, errors.New("notarized BTG header parent mismatch")
	}
	first := sha256.Sum256(header)
	second := sha256.Sum256(first[:])
	reverseBytes(second[:])
	if hex.EncodeToString(second[:]) != strings.ToLower(event.Hash) {
		return notaryRecord{}, errors.New("notarized BTG header hash mismatch")
	}
	return notaryRecord{
		Hash:         strings.ToLower(event.Hash),
		PreviousHash: strings.ToLower(event.PreviousHash),
		Height:       *event.Height,
		NotaryHash:   strings.ToLower(event.NotaryHash),
		NotaryHeight: *event.NotaryHeight,
		TxID:         strings.ToLower(event.TxID),
		Vout:         *event.Vout,
		Header:       strings.ToLower(event.Header),
	}, nil
}

func reverseBytes(data []byte) {
	for i, j := 0, len(data)-1; i < j; i, j = i+1, j-1 {
		data[i], data[j] = data[j], data[i]
	}
}

type notaryQuery struct {
	chain       string
	height      *uint32
	hash        string
	chainOffset int
}

func parseNotaryQuery(r *http.Request) (notaryQuery, error) {
	allowed := map[string]bool{"chain": true, "height": true, "hash": true, "chainOffset": true}
	values := r.URL.Query()
	for key, repeated := range values {
		if !allowed[key] {
			return notaryQuery{}, fmt.Errorf("unknown query parameter %q", key)
		}
		if len(repeated) != 1 || repeated[0] == "" {
			return notaryQuery{}, fmt.Errorf("invalid %s parameter", key)
		}
	}
	query := notaryQuery{chain: values.Get("chain"), hash: values.Get("hash")}
	if query.chain != "" && !hashPattern.MatchString(query.chain) {
		return notaryQuery{}, errors.New("invalid chain anchor")
	}
	if query.hash != "" && !hashPattern.MatchString(query.hash) {
		return notaryQuery{}, errors.New("invalid hash")
	}
	if values.Has("height") && values.Has("hash") {
		return notaryQuery{}, errors.New("height and hash are mutually exclusive")
	}
	if values.Has("height") {
		height, err := strconv.ParseUint(values.Get("height"), 10, 32)
		if err != nil {
			return notaryQuery{}, errors.New("invalid height")
		}
		parsed := uint32(height)
		query.height = &parsed
	}
	if values.Has("chainOffset") {
		offset, err := strconv.ParseUint(values.Get("chainOffset"), 10, 31)
		if err != nil {
			return notaryQuery{}, errors.New("invalid chainOffset")
		}
		query.chainOffset = int(offset)
	}
	return query, nil
}

type notaryChain struct {
	TipHash         string `json:"tipHash"`
	TipHeight       uint32 `json:"tipHeight"`
	NoteCount       int    `json:"noteCount"`
	HistoryComplete bool   `json:"historyComplete"`
}

func notarySyncingResponse(cache *notaryEvidenceCache) map[string]interface{} {
	return map[string]interface{}{
		"apiVersion": 1,
		"status":     "syncing",
		"network": map[string]string{
			"chain": "notarynet", "genesisHash": cache.identityGenesis, "challengeHash": cache.identityChallenge,
		},
		"snapshot":   map[string]interface{}{"hash": cache.snapshotHash, "height": cache.snapshotHeight},
		"validation": "intrinsic-pow", "weightingPower": 2,
		"chains": []notaryChain{}, "totalChains": 0, "chainOffset": 0,
		"selectedChain": nil, "notes": []map[string]interface{}{}, "lookup": nil,
		"progress": map[string]uint32{"nextHeight": cache.nextHeight, "nextOffset": cache.nextOffset},
	}
}

func (b *BGoldRPC) notaryReadyResponse(cache *notaryEvidenceCache, query notaryQuery) (map[string]interface{}, int) {
	tips := cache.branchTips()
	start := query.chainOffset
	chains := make([]notaryChain, 0)
	if start < len(tips) {
		end := start + notaryPageLimit
		if end > len(tips) {
			end = len(tips)
		}
		chains = append(chains, tips[start:end]...)
	}
	response := map[string]interface{}{
		"apiVersion": 1, "status": "ready",
		"network": map[string]string{
			"chain": "notarynet", "genesisHash": cache.identityGenesis, "challengeHash": cache.identityChallenge,
		},
		"snapshot":   map[string]interface{}{"hash": cache.snapshotHash, "height": cache.snapshotHeight},
		"validation": "intrinsic-pow", "weightingPower": 2,
		"chains": chains, "totalChains": len(tips), "chainOffset": start,
		"selectedChain": nil, "notes": []map[string]interface{}{}, "lookup": nil,
	}
	anchor := query.chain
	if anchor == "" && len(tips) > 0 {
		anchor = tips[0].TipHash
	}
	var selected []notaryRecord
	if anchor != "" {
		node, exists := cache.records[strings.ToLower(anchor)]
		if !exists {
			return map[string]interface{}{"error": "unknown chain anchor"}, http.StatusNotFound
		}
		selected = cache.ancestry(node)
	}
	if len(selected) > 0 {
		tip := selected[0]
		response["selectedChain"] = notaryChain{
			TipHash: tip.Hash, TipHeight: tip.Height, NoteCount: len(selected), HistoryComplete: selected[len(selected)-1].Height == 1,
		}
		if query.height != nil {
			response["lookup"] = b.lookupSelectedHeight(selected, tip.Height, *query.height, cache.snapshotHeight)
		}
		notes := append([]notaryRecord(nil), selected...)
		sort.Slice(notes, func(i, j int) bool { return notes[i].EventOrder > notes[j].EventOrder })
		if len(notes) > notaryPageLimit {
			notes = notes[:notaryPageLimit]
		}
		result := make([]map[string]interface{}, 0, len(notes))
		for _, note := range notes {
			result = append(result, b.notaryRecordJSON(note, cache.snapshotHeight))
		}
		response["notes"] = result
	} else if query.height != nil {
		response["lookup"] = map[string]interface{}{"status": "not_found", "height": *query.height}
	}
	if query.hash != "" {
		if note, exists := cache.records[strings.ToLower(query.hash)]; exists {
			response["lookup"] = map[string]interface{}{"status": "found", "height": note.Height, "block": b.notaryRecordJSON(note, cache.snapshotHeight)}
		} else {
			response["lookup"] = map[string]interface{}{"status": "not_found"}
		}
	}
	return response, http.StatusOK
}

func (cache *notaryEvidenceCache) branchTips() []notaryChain {
	children := make(map[string]bool, len(cache.records))
	counts := make(map[string]int, len(cache.records))
	ordered := make([]notaryRecord, 0, len(cache.records))
	for _, record := range cache.records {
		ordered = append(ordered, record)
		if _, exists := cache.records[record.PreviousHash]; exists {
			children[record.PreviousHash] = true
		}
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].Height != ordered[j].Height {
			return ordered[i].Height < ordered[j].Height
		}
		return ordered[i].Hash < ordered[j].Hash
	})
	for _, record := range ordered {
		count := 1
		if parent, exists := cache.records[record.PreviousHash]; exists && uint64(parent.Height)+1 == uint64(record.Height) {
			count += counts[parent.Hash]
		}
		counts[record.Hash] = count
	}
	tips := make([]notaryChain, 0)
	for _, record := range ordered {
		if children[record.Hash] {
			continue
		}
		tips = append(tips, notaryChain{
			TipHash: record.Hash, TipHeight: record.Height, NoteCount: counts[record.Hash],
			HistoryComplete: counts[record.Hash] == int(record.Height),
		})
	}
	sort.Slice(tips, func(i, j int) bool {
		if tips[i].TipHeight != tips[j].TipHeight {
			return tips[i].TipHeight > tips[j].TipHeight
		}
		return tips[i].TipHash < tips[j].TipHash
	})
	return tips
}

func (cache *notaryEvidenceCache) ancestry(node notaryRecord) []notaryRecord {
	ancestors := make([]notaryRecord, 0)
	for {
		ancestors = append(ancestors, node)
		parent, exists := cache.records[node.PreviousHash]
		if !exists || uint64(parent.Height)+1 != uint64(node.Height) {
			return ancestors
		}
		node = parent
	}
}

func (b *BGoldRPC) lookupSelectedHeight(nodes []notaryRecord, tipHeight, height, snapshotHeight uint32) map[string]interface{} {
	if height > tipHeight {
		return map[string]interface{}{"status": "not_found", "height": height}
	}
	for _, node := range nodes {
		if node.Height == height {
			return map[string]interface{}{"status": "found", "height": height, "block": b.notaryRecordJSON(node, snapshotHeight)}
		}
	}
	return map[string]interface{}{"status": "gap", "height": height}
}

func (b *BGoldRPC) notaryRecordJSON(note notaryRecord, snapshotHeight uint32) map[string]interface{} {
	depth := uint64(snapshotHeight) - uint64(note.NotaryHeight) + 1
	weight := new(big.Int).SetUint64(depth)
	weight.Mul(weight, weight)
	return map[string]interface{}{
		"hash": note.Hash, "previousHash": note.PreviousHash, "height": note.Height,
		"notaryHash": note.NotaryHash, "notaryHeight": note.NotaryHeight,
		"txid": note.TxID, "vout": note.Vout, "depth": depth, "weight": weight.String(),
	}
}
