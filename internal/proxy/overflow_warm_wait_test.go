package proxy

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/constants"
)

// A lane that sets both flexinfer.ai/overflow-warm-stay and
// flexinfer.ai/overflow-wait: a conversation the lane has read stays on it at
// once and is never held for a seat elsewhere, while a request the lane has
// not seen is held and goes to whichever lane frees first.
func TestOverflowWarmStayComesBeforeTheHoldForAFreeSeat(t *testing.T) {
	ann := overflowWaitAnn("twin", "30s")
	ann[constants.AnnotationOverflowWarmStay] = "1"
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 1, ann),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 1, nil))

	rec := f.serve(t, rawChatReq(warmTurn1))
	require.Equal(t, "home", rec.Header().Get(headerServedBy))
	inFlight(f.p, "home", 1)
	inFlight(f.p, "twin", 1)

	rec = answer(t, serveAsync(f.p, rawChatReq(warmTurn2)))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "home;stayed="+overflowStayWarmPrefix, rec.Header().Get(headerOverflowRoute))
	assert.Equal(t, "home", rec.Header().Get(headerServedBy))
	assert.Zero(t, f.served("twin"))
	requireNoHolds(t, f.p)

	done := serveAsync(f.p, chatReq("home"))
	waitHeld(t, f.p, "home", 1)
	f.p.decrementConnections("twin")
	rec = answer(t, done)
	require.Equal(t, http.StatusOK, rec.Code)
	assertWaitedRoute(t, "home->twin", rec)
	assert.Equal(t, 1, f.served("twin"))
	requireNoHolds(t, f.p)
}
