package proxy

import (
	"bytes"
	"container/list"
	"encoding/json"
	"hash/maphash"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/constants"
)

// Warm prefixes: which chat prompts a lane was sent lately.
//
// Overflow (overflow_route.go) moves a request off a full lane. For a turn of
// a long conversation that is a bad trade: the target has never seen the
// prompt and reads all of it again, while the source picks the session up
// from its prompt cache as soon as a slot frees. A source annotated
//
//	flexinfer.ai/overflow-warm-stay: "<bytes>"
//
// keeps a chat completion of which it already holds at least that much.
//
// The proxy knows this from its own traffic. For each request forwarded to
// an annotated lane it records a hash of the whole messages array. The next
// turn of a conversation has that array as a prefix, so the longest recorded
// messages[:k] of a new request is what the lane has already read, measured
// in bytes of the message elements. The hash is over each element's raw bytes
// as sent: a caller that re-serializes its history with other spacing or key
// order between turns gets no match, and its requests overflow as before.
//
// Only messages is compared. A caller that changes its tools or chat template
// arguments between turns still matches, though the engine must then read
// the prompt again.
//
// The record is a guess at the engine's cache, not a view of it. It is kept
// in this proxy replica only, bounded per lane, and aged out, since the proxy
// does not see an engine restart as such; it is also dropped when a request
// finds the Model not Ready. A wrong guess costs a wait, never an answer.

const (
	// warmPrefixTTL is how long a recorded prompt counts as warm.
	warmPrefixTTL = 30 * time.Minute
	// warmPrefixesPerLane bounds a lane's record; the oldest entry goes first.
	warmPrefixesPerLane = 512
)

// overflowStayWarmPrefix is the skipped reason of a request that stays on its
// full lane because the lane has most of its prompt cached. No target was
// considered, so its target label is overflowTargetNone.
const (
	overflowStayWarmPrefix = "warm_prefix"
	overflowTargetNone     = "none"
)

// warmPrefixSeed is per process: hashes never leave the replica.
var warmPrefixSeed = maphash.MakeSeed()

// warmPrefix identifies the first messages of a chat: a hash of their raw
// JSON and its length in bytes.
type warmPrefix struct {
	hash  uint64
	bytes int
}

// messagePrefixes returns the warmPrefix of every messages[:k] of a chat
// completion body, shortest first, or nil when body is not one JSON object
// with a non-empty messages array. It reads the body once, one message at a
// time. A repeated messages key resolves to its last occurrence, as in
// topLevelField.
func messagePrefixes(body []byte) []warmPrefix {
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	var prefixes []warmPrefix
	var raw json.RawMessage // reused for every value
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil
		}
		if key != "messages" {
			if err := dec.Decode(&raw); err != nil {
				return nil
			}
			continue
		}
		if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
			return nil
		}
		prefixes = prefixes[:0]
		var h maphash.Hash
		h.SetSeed(warmPrefixSeed)
		total := 0
		for dec.More() {
			if err := dec.Decode(&raw); err != nil {
				return nil
			}
			_, _ = h.Write(raw)
			_ = h.WriteByte(0) // JSON never holds a raw NUL, so this ends the element
			total += len(raw)
			prefixes = append(prefixes, warmPrefix{hash: h.Sum64(), bytes: total})
		}
		if _, err := dec.Token(); err != nil { // the closing bracket
			return nil
		}
	}
	if _, err := dec.Token(); err != nil { // the closing brace
		return nil
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil
	}
	return prefixes
}

// warmPrefixStore holds every opted-in lane's record. The zero value is ready.
type warmPrefixStore struct {
	lanes TypedSyncMap[string, *laneWarmPrefixes]
	// warned holds the lane and value of each unparseable annotation logged.
	warned TypedSyncMap[string, struct{}]
}

// laneWarmPrefixes is one lane's record, newest first.
type laneWarmPrefixes struct {
	mu      sync.Mutex
	entries map[warmPrefix]*list.Element
	order   list.List // of warmPrefixEntry
}

type warmPrefixEntry struct {
	prefix warmPrefix
	at     time.Time
}

// add records prefix as sent at now and drops what is over the bound.
func (l *laneWarmPrefixes) add(prefix warmPrefix, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e, ok := l.entries[prefix]; ok {
		l.order.Remove(e)
	}
	if l.entries == nil {
		l.entries = make(map[warmPrefix]*list.Element)
	}
	l.entries[prefix] = l.order.PushFront(warmPrefixEntry{prefix: prefix, at: now})
	for l.order.Len() > warmPrefixesPerLane {
		l.removeLocked(l.order.Back())
	}
}

// longest returns the byte length of the longest of prefixes (shortest
// first) recorded within the TTL, or 0.
func (l *laneWarmPrefixes) longest(prefixes []warmPrefix, now time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	for e := l.order.Back(); e != nil && now.Sub(e.Value.(warmPrefixEntry).at) > warmPrefixTTL; e = l.order.Back() {
		l.removeLocked(e)
	}
	for i := len(prefixes) - 1; i >= 0; i-- {
		if _, ok := l.entries[prefixes[i]]; ok {
			return prefixes[i].bytes
		}
	}
	return 0
}

func (l *laneWarmPrefixes) remove(prefix warmPrefix) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e, ok := l.entries[prefix]; ok {
		l.removeLocked(e)
	}
}

func (l *laneWarmPrefixes) removeLocked(e *list.Element) {
	delete(l.entries, l.order.Remove(e).(warmPrefixEntry).prefix)
}

// overflowWarmStay parses m's flexinfer.ai/overflow-warm-stay: the warm bytes
// from which a request is not moved, or 0 when the lane does not opt in. An
// unparseable value is off, and logged once.
func (p *Proxy) overflowWarmStay(m *aiv1alpha2.Model) int {
	if m == nil {
		return 0
	}
	raw := strings.TrimSpace(m.Annotations[constants.AnnotationOverflowWarmStay])
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		if _, logged := p.warmPrefixes.warned.LoadOrStore(m.Name+"="+raw, struct{}{}); !logged {
			slog.Warn("ignoring unparseable overflow-warm-stay annotation", "model", m.Name, "value", raw)
		}
		return 0
	}
	return n
}

// recordWarmPrefix notes that lane is about to be sent this chat completion.
// serveProxy calls it for every lane a request reaches, so the record follows
// a request that overflow or class routing moved. A prompt under the lane's
// threshold could never keep a request there and is not recorded, which
// leaves the bounded record to the long conversations.
func (p *Proxy) recordWarmPrefix(r *http.Request, lane string, body []byte) {
	if !strings.HasSuffix(r.URL.Path, "/v1/chat/completions") {
		return
	}
	stay := p.overflowWarmStay(p.peekModel(r.Context(), lane))
	if stay == 0 || len(body) < stay {
		return
	}
	prefixes := messagePrefixes(body)
	if len(prefixes) == 0 {
		return
	}
	whole := prefixes[len(prefixes)-1]
	if whole.bytes < stay {
		return
	}
	record, _ := p.warmPrefixes.lanes.LoadOrStore(lane, &laneWarmPrefixes{})
	record.add(whole, time.Now())
}

// forgetWarmPrefix drops a prompt the lane refused as longer than its context
// (context_overflow.go): it never read it, and must not hold its next turn.
func (p *Proxy) forgetWarmPrefix(lane string, body []byte) {
	record, ok := p.warmPrefixes.lanes.Load(lane)
	if !ok {
		return
	}
	if prefixes := messagePrefixes(body); len(prefixes) > 0 {
		record.remove(prefixes[len(prefixes)-1])
	}
}

// staysForWarmPrefix reports whether the full lane m keeps this request
// because it has already read enough of its prompt, and tells the caller so.
func (p *Proxy) staysForWarmPrefix(w http.ResponseWriter, r *http.Request, m *aiv1alpha2.Model, body []byte) bool {
	stay := p.overflowWarmStay(m)
	if stay == 0 || len(body) < stay || !strings.HasSuffix(r.URL.Path, "/v1/chat/completions") {
		return false
	}
	record, ok := p.warmPrefixes.lanes.Load(m.Name)
	if !ok {
		return false
	}
	warm := record.longest(messagePrefixes(body), time.Now())
	if warm < stay {
		return false
	}
	overflowRouteTotal.WithLabelValues(m.Name, overflowTargetNone, overflowRouteSkipped, overflowStayWarmPrefix).Inc()
	w.Header().Set(headerOverflowRoute, m.Name+";stayed="+overflowStayWarmPrefix)
	slog.Debug("overflow route: staying on source", "model", m.Name, "reason", overflowStayWarmPrefix, "warm_bytes", warm)
	return true
}
