package proxy

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/constants"
)

const (
	warmSystem = `{"role":"system","content":"be brief, \"quoted\" [and] {braced}"}`
	warmUser1  = `{"role":"user","content":"first question"}`
	warmReply1 = `{"role":"assistant","content":"first answer"}`
	warmUser2  = `{"role":"user","content":"second question"}`
)

func chatBody(model string, messages ...string) string {
	return `{"model":"` + model + `","messages":[` + strings.Join(messages, ",") + `],"stream":false}`
}

func whole(t *testing.T, body string) warmPrefix {
	t.Helper()
	prefixes := messagePrefixes([]byte(body))
	require.NotEmpty(t, prefixes)
	return prefixes[len(prefixes)-1]
}

func TestMessagePrefixesOfALaterTurnContainTheEarlierTurn(t *testing.T) {
	first := messagePrefixes([]byte(chatBody("home", warmSystem, warmUser1)))
	later := messagePrefixes([]byte(chatBody("other", warmSystem, warmUser1, warmReply1, warmUser2)))

	require.Len(t, first, 2)
	require.Len(t, later, 4)
	assert.Equal(t, first, later[:2])
	assert.Equal(t, len(warmSystem), first[0].bytes)
	assert.Equal(t, len(warmSystem)+len(warmUser1), first[1].bytes)
}

func TestMessagePrefixesHashElementsAsSent(t *testing.T) {
	base := whole(t, chatBody("home", warmSystem, warmUser1))

	spaced := whole(t, "{ \"messages\" : [\n "+warmSystem+" ,\n\t"+warmUser1+" \n] }")
	assert.Equal(t, base, spaced, "space between elements is not part of a message")

	repeated := whole(t, `{"messages":[`+warmUser2+`],"messages":[`+warmSystem+`,`+warmUser1+`]}`)
	assert.Equal(t, base, repeated, "the last of a repeated key counts")

	for name, body := range map[string]string{
		"key order":        chatBody("home", warmSystem, `{"content":"first question","role":"user"}`),
		"space inside":     chatBody("home", warmSystem, `{"role": "user","content":"first question"}`),
		"order":            chatBody("home", warmUser1, warmSystem),
		"element boundary": chatBody("home", `"a"`, `"b"`),
	} {
		assert.NotEqual(t, base, whole(t, body), name)
	}
	assert.NotEqual(t, whole(t, `{"messages":[1,23]}`), whole(t, `{"messages":[12,3]}`), "elements do not run together")
}

func TestMessagePrefixesOfABodyWithoutUsableMessages(t *testing.T) {
	for name, body := range map[string]string{
		"empty":             ``,
		"not an object":     `[` + warmUser1 + `]`,
		"no messages":       `{"model":"home","prompt":"hi"}`,
		"nested messages":   `{"metadata":{"messages":[` + warmUser1 + `]}}`,
		"empty messages":    `{"messages":[]}`,
		"null messages":     `{"messages":null}`,
		"string messages":   `{"messages":"hi"}`,
		"object messages":   `{"messages":{"role":"user"}}`,
		"cut in a message":  `{"messages":[` + warmUser1 + `,{"role":"us`,
		"cut after a comma": `{"messages":[` + warmUser1 + `,`,
		"unclosed array":    `{"messages":[` + warmUser1 + `}`,
		"unclosed object":   `{"messages":[` + warmUser1 + `]`,
		"bad later field":   `{"messages":[` + warmUser1 + `],"stream":tru}`,
		"trailing data":     `{"messages":[` + warmUser1 + `]} {}`,
	} {
		assert.Empty(t, messagePrefixes([]byte(body)), name)
	}
}

func TestLaneWarmPrefixesMatchTheLongestRecorded(t *testing.T) {
	now := time.Now()
	short := chatBody("home", warmSystem)
	long := chatBody("home", warmSystem, warmUser1, warmReply1)
	next := messagePrefixes([]byte(chatBody("home", warmSystem, warmUser1, warmReply1, warmUser2)))

	var l laneWarmPrefixes
	assert.Zero(t, l.longest(next, now), "an empty record")

	l.add(whole(t, chatBody("home", warmUser2, warmUser1)), now)
	assert.Zero(t, l.longest(next, now), "another conversation")

	l.add(whole(t, long), now)
	l.add(whole(t, short), now)
	assert.Equal(t, len(warmSystem)+len(warmUser1)+len(warmReply1), l.longest(next, now))

	l.remove(whole(t, long))
	assert.Equal(t, len(warmSystem), l.longest(next, now))
	assert.Zero(t, l.longest(nil, now))
}

func TestLaneWarmPrefixesEvictTheOldest(t *testing.T) {
	now := time.Now()
	at := func(i int) warmPrefix { return warmPrefix{hash: uint64(i), bytes: i + 1} }
	has := func(l *laneWarmPrefixes, i int) bool { return l.longest([]warmPrefix{at(i)}, now) > 0 }

	var l laneWarmPrefixes
	for i := 0; i < warmPrefixesPerLane; i++ {
		l.add(at(i), now)
	}
	l.add(at(0), now) // sent again: now the newest
	l.add(at(warmPrefixesPerLane), now)

	assert.True(t, has(&l, 0))
	assert.False(t, has(&l, 1), "the oldest went")
	assert.True(t, has(&l, 2))
	assert.True(t, has(&l, warmPrefixesPerLane))
	assert.Len(t, l.entries, warmPrefixesPerLane)
	assert.Equal(t, warmPrefixesPerLane, l.order.Len())
}

func TestLaneWarmPrefixesExpire(t *testing.T) {
	start := time.Now()
	a, b := warmPrefix{hash: 1, bytes: 10}, warmPrefix{hash: 2, bytes: 20}
	var l laneWarmPrefixes
	l.add(a, start)
	l.add(b, start)
	l.add(a, start.Add(time.Minute)) // refreshed

	assert.Equal(t, 20, l.longest([]warmPrefix{a, b}, start.Add(warmPrefixTTL)))
	assert.Equal(t, 10, l.longest([]warmPrefix{a, b}, start.Add(warmPrefixTTL+time.Second)))
	assert.Len(t, l.entries, 1, "an expired entry is freed")
	assert.Zero(t, l.longest([]warmPrefix{a, b}, start.Add(warmPrefixTTL+2*time.Minute)))
	assert.Empty(t, l.entries)
}

func TestLaneWarmPrefixesConcurrentUse(t *testing.T) {
	var l laneWarmPrefixes
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 2*warmPrefixesPerLane; i++ {
				k := warmPrefix{hash: uint64(i * (g + 1)), bytes: 1}
				l.add(k, time.Now())
				l.longest([]warmPrefix{k}, time.Now())
				l.remove(k)
			}
		}()
	}
	wg.Wait()
}

func TestOverflowWarmStayAnnotation(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	p := &Proxy{}
	lane := func(v string) *aiv1alpha2.Model {
		return classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, map[string]string{constants.AnnotationOverflowWarmStay: v})
	}
	assert.Zero(t, p.overflowWarmStay(nil))
	assert.Zero(t, p.overflowWarmStay(classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, nil)))
	assert.Zero(t, p.overflowWarmStay(lane("")))
	assert.Zero(t, p.overflowWarmStay(lane("0")))
	assert.Equal(t, 32768, p.overflowWarmStay(lane(" 32768 ")))
	assert.Empty(t, logs.String())

	for _, v := range []string{"32k", "-1", "1.5"} {
		assert.Zero(t, p.overflowWarmStay(lane(v)), v)
		assert.Zero(t, p.overflowWarmStay(lane(v)), v)
	}
	assert.Equal(t, 3, strings.Count(logs.String(), "overflow-warm-stay"), "each value is logged once")
}

func rawChatReq(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func warmHome(stay string) *aiv1alpha2.Model {
	ann := overflowTo("twin")
	if stay != "" {
		ann[constants.AnnotationOverflowWarmStay] = stay
	}
	return classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, ann)
}

// The two turns of one conversation, and the bytes of the first.
var (
	warmTurn1      = chatBody("home", warmSystem, warmUser1)
	warmTurn2      = chatBody("home", warmSystem, warmUser1, warmReply1, warmUser2)
	warmTurn1Bytes = len(warmSystem) + len(warmUser1)
)

func TestOverflowRouteKeepsAWarmConversationOnItsFullLane(t *testing.T) {
	for name, tc := range map[string]struct {
		stay  string
		stays bool
	}{
		"at the threshold":    {strconv.Itoa(warmTurn1Bytes), true},
		"over the threshold":  {"1", true},
		"under the threshold": {strconv.Itoa(warmTurn1Bytes + 1), false},
		"annotation unset":    {"", false},
		"annotation zero":     {"0", false},
		"annotation invalid":  {"lots", false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSpillFixture(t, warmHome(tc.stay), classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
			before := overflowCount(overflowTargetNone, overflowRouteSkipped, overflowStayWarmPrefix)
			rec := f.serve(t, rawChatReq(warmTurn1))
			require.Equal(t, "home", rec.Header().Get(headerServedBy))
			assert.Empty(t, rec.Header().Get(headerOverflowRoute))
			inFlight(f.p, "home", 2)

			rec = f.serve(t, rawChatReq(warmTurn2))

			require.Equal(t, http.StatusOK, rec.Code)
			after := overflowCount(overflowTargetNone, overflowRouteSkipped, overflowStayWarmPrefix)
			if tc.stays {
				assert.Equal(t, "home", rec.Header().Get(headerServedBy))
				assert.Equal(t, "home;stayed=warm_prefix", rec.Header().Get(headerOverflowRoute))
				assert.Len(t, f.body(t, "home")["messages"], 4, "the source gets the whole body")
				assert.Zero(t, f.served("twin"))
				assert.Equal(t, before+1, after)
				return
			}
			assert.Equal(t, "home->twin", rec.Header().Get(headerOverflowRoute))
			assert.Equal(t, 1, f.served("twin"))
			assert.Equal(t, before, after)
		})
	}
}

func TestOverflowRouteMovesAConversationTheLaneHasNotSeen(t *testing.T) {
	f := newSpillFixture(t, warmHome("1"), classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
	f.serve(t, rawChatReq(warmTurn1))
	inFlight(f.p, "home", 2)

	for name, req := range map[string]*http.Request{
		"another conversation": rawChatReq(chatBody("home", warmSystem, warmUser2)),
		"no messages":          rawChatReq(`{"model":"home","prompt":"first question"}`),
		"another path": func() *http.Request {
			req := rawChatReq(warmTurn2)
			req.URL.Path = "/v1/completions"
			return req
		}(),
	} {
		rec := f.serve(t, req)
		assert.Equal(t, "home->twin", rec.Header().Get(headerOverflowRoute), name)
	}
}

func TestWarmPrefixFollowsAMovedRequest(t *testing.T) {
	// The first turn names home and is moved to twin, by overflow or by class
	// routing. The second turn names twin, which is full by then.
	stay := func(to string) map[string]string {
		return map[string]string{annotationOverflowTo: to, constants.AnnotationOverflowWarmStay: "1"}
	}
	for name, tc := range map[string]struct {
		homeAnn map[string]string
		class   string
		busy    int
	}{
		"overflow":      {stay("twin"), "", 2},
		"class routing": {map[string]string{annotationBackgroundTo: "twin"}, "background", 0},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSpillFixture(t,
				classModel("home", aiv1alpha2.ModelPhaseReady, 131072, 2, tc.homeAnn),
				classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, stay("third")),
				classModel("third", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
			inFlight(f.p, "home", tc.busy)
			first := rawChatReq(warmTurn1)
			first.Header.Set(headerQoS, tc.class)
			require.Equal(t, "twin", f.serve(t, first).Header().Get(headerServedBy))
			_, onHome := f.p.warmPrefixes.lanes.Load("home")
			assert.False(t, onHome, "home never read the prompt")

			inFlight(f.p, "twin", 2)
			rec := f.serve(t, rawChatReq(strings.Replace(warmTurn2, `"home"`, `"twin"`, 1)))

			assert.Equal(t, "twin;stayed=warm_prefix", rec.Header().Get(headerOverflowRoute))
			assert.Equal(t, "twin", rec.Header().Get(headerServedBy))
			assert.Zero(t, f.served("third"))
		})
	}
}

func TestWarmPrefixRecordsOnlyWhatCanCount(t *testing.T) {
	f := newSpillFixture(t, warmHome(strconv.Itoa(warmTurn1Bytes+1)), classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
	f.serve(t, rawChatReq(warmTurn1))
	f.serve(t, rawChatReq(strings.Replace(warmTurn2, `"home"`, `"twin"`, 1)))

	_, ok := f.p.warmPrefixes.lanes.Load("home")
	assert.False(t, ok, "a prompt under the threshold")
	_, ok = f.p.warmPrefixes.lanes.Load("twin")
	assert.False(t, ok, "a lane that does not opt in")
}

func TestWarmPrefixIsDroppedWhenTheLaneIsNotReady(t *testing.T) {
	// A parked Model answers 404 without a cold start, so the request ends.
	home := warmHome("1")
	home.Status.Phase = aiv1alpha2.ModelPhaseIdle
	off := false
	home.Spec.LiteLLM = &aiv1alpha2.LiteLLMSpec{Enabled: &off}
	f := newSpillFixture(t, home)
	f.p.recordWarmPrefix(rawChatReq(warmTurn1), "home", []byte(warmTurn1))
	_, ok := f.p.warmPrefixes.lanes.Load("home")
	require.True(t, ok)

	rec := f.serve(t, rawChatReq(warmTurn2))

	require.Equal(t, http.StatusNotFound, rec.Code)
	_, ok = f.p.warmPrefixes.lanes.Load("home")
	assert.False(t, ok)
}

func TestWarmPrefixForgetsAPromptOverTheLanesContext(t *testing.T) {
	ann := map[string]string{annotationContextOverflowTo: "big", constants.AnnotationOverflowWarmStay: "1"}
	f := newOverflowFixture(t, http.StatusBadRequest, vllmRendererContextError, ann, nil, aiv1alpha2.ModelPhaseReady)

	rec := f.serve(t)

	require.Equal(t, "small->big", rec.Header().Get(headerContextOverflow))
	record, ok := f.p.warmPrefixes.lanes.Load("small")
	require.True(t, ok)
	assert.Empty(t, record.entries)
}

// BenchmarkMessagePrefixes reads a ~500 KB agent conversation: 200 messages
// of about 2.5 KB with escaped newlines and quotes.
func BenchmarkMessagePrefixes(b *testing.B) {
	text := strings.Repeat(`a line of tool output with \"quotes\" and a path /src/main.go\n`, 39)
	messages := make([]string, 200)
	for i := range messages {
		messages[i] = fmt.Sprintf(`{"role":"user","content":"%d %s"}`, i, text)
	}
	body := []byte(chatBody("home", messages...))
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		if len(messagePrefixes(body)) != len(messages) {
			b.Fatal("messages not read")
		}
	}
}
