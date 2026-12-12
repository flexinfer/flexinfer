package controllers

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
)

// The proxy wakes a standby copy of a saturated label group by stamping
// demand on it (internal/proxy/standby.go) and leaves the rest to this
// election. These cases pin what that stamp can and cannot do on a
// multi-model card: 24 GiB, a Ready text lane at priority 300 and a parked
// 3.3 GB Orpheus copy.
func TestStandbyDemandJoinsWithinBudgetAndNeverDisplaces(t *testing.T) {
	const cardMB = 24576
	now := time.Now()
	fresh, stale := timePtr(now.Add(-10*time.Second)), timePtr(now.Add(-3*time.Minute))

	resident := func(vramMB int64, demand *time.Time) *aiv1alpha2.Model {
		return withVRAMEst(makeSharedModel("text-lane", 300, aiv1alpha2.ModelPhaseReady, demand, nil), vramMB)
	}
	standby := func(priority int32, demand *time.Time) *aiv1alpha2.Model {
		return withVRAMEst(makeSharedModel("orpheus-copy", priority, aiv1alpha2.ModelPhaseIdle, demand, nil), 3300)
	}
	elect := func(group ...*aiv1alpha2.Model) map[string]bool {
		return names(chooseSharedGroupLeaders(group, now, true, cardMB, false))
	}

	t.Run("no room beside a lane that claims the whole card", func(t *testing.T) {
		assert.Equal(t, map[string]bool{"text-lane": true},
			elect(resident(23200, fresh), standby(250, fresh)))
	})

	t.Run("joins a card that has room, beside the resident", func(t *testing.T) {
		assert.Equal(t, map[string]bool{"text-lane": true, "orpheus-copy": true},
			elect(resident(19000, fresh), standby(250, fresh)))
	})

	t.Run("a lower-priority standby does not take the card from an idle resident", func(t *testing.T) {
		assert.Equal(t, map[string]bool{"text-lane": true},
			elect(resident(23200, stale), standby(250, fresh)))
	})

	t.Run("an equal-priority standby does take it from an idle resident", func(t *testing.T) {
		// Why a standby's gpu.priority belongs below every lane it must not evict.
		assert.Equal(t, map[string]bool{"orpheus-copy": true},
			elect(resident(23200, stale), standby(300, fresh)))
	})

	t.Run("a stamp older than the demand window no longer counts", func(t *testing.T) {
		assert.Equal(t, map[string]bool{"text-lane": true},
			elect(resident(19000, fresh), standby(250, stale)))
	})
}
