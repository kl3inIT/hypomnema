package daemon

import (
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/dockerreap"
	"github.com/kl3inIT/hypomnema/internal/node/dockerreap/dockertest"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario: issue #2593. The node restarts after its Dispatches' workers made containers: the first cleanup pass
// removes what a Dispatch the node no longer holds live made, counts what each holds, and keeps the live one's, the
// owner's and another node's.
func TestTheCleanupRemovesTheDockerObjectsOfDispatchesNotLive(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := statedb.Open(ctx, filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	for _, id := range []string{"dsp_live", "dsp_ended"} {
		added, err := db.AddOffer(ctx, nodeproto.Offer{DispatchID: id}, nodeproto.Report{
			ReportID: "rep_" + id, Kind: nodeproto.ReportAccept, DispatchID: id,
		})
		require.NoError(t, err)
		require.True(t, added)
	}
	_, err = db.End(ctx, "dsp_ended", nodeproto.Report{ReportID: "rep_end", Kind: nodeproto.ReportFinished,
		DispatchID: "dsp_ended"})
	require.NoError(t, err)

	engine := dockertest.Start(t)
	setup := dockerreap.Setup{Socket: engine.Socket, Node: "/home/n"}
	live := engine.AddContainer(setup.Labels("dsp_live"), 5, 0)
	ended := engine.AddContainer(setup.Labels("dsp_ended"), 10, 100)
	endedVolume := engine.VolumesOf(ended)[0]
	// A Dispatch the node forgot, as one whose worker ran when the node went down and that was released meanwhile.
	forgotten := engine.AddContainer(setup.Labels("dsp_forgotten"), 1, 0)
	engine.AddVolume("forgotten-data", setup.Labels("dsp_forgotten"), 2)
	owners := engine.AddContainer(nil, 1000, 1000)
	otherNode := engine.AddContainer(dockerreap.Setup{Node: "/home/other"}.Labels("dsp_forgotten"), 1, 0)

	d := New(Config{Maintenance: &Maintenance{Docker: setup.Reaper(nil)}}, db, nil, slog.New(slog.DiscardHandler))

	var dry CleanupReport
	dry.DryRun = true
	d.cleanDocker(diskguard.WithDryRun(ctx), &dry)
	assert.Len(t, engine.Containers(), 5, "a dry run removes nothing")
	assert.Equal(t, []RemovedClass{{Class: ClassDocker, Count: 2, Bytes: 113}}, dry.Removed)

	var r CleanupReport
	d.cleanDocker(ctx, &r)

	assert.Equal(t, []RemovedClass{{Class: ClassDocker, Count: 2, Bytes: 113}}, r.Removed)
	assert.Equal(t, []ReportItem{{Class: ClassDocker, ID: "dsp_live", Reason: KeepInUse}}, r.Kept)
	assert.False(t, engine.HasContainer(ended))
	assert.False(t, engine.HasVolume(endedVolume))
	assert.False(t, engine.HasContainer(forgotten))
	assert.False(t, engine.HasVolume("forgotten-data"))
	assert.True(t, engine.HasContainer(live))
	assert.True(t, engine.HasContainer(owners))
	assert.True(t, engine.HasContainer(otherNode))
}

func TestTheCleanupSaysWhenDockerDoesNotAnswer(t *testing.T) {
	t.Parallel()

	reaper := dockerreap.Setup{Socket: filepath.Join(t.TempDir(), "none.sock"), Node: "/home/n"}.Reaper(nil)
	d := New(Config{Maintenance: &Maintenance{Docker: reaper}}, nil, nil, slog.New(slog.DiscardHandler))

	var r CleanupReport
	d.cleanDocker(t.Context(), &r)
	assert.Equal(t, []ReportItem{{Class: ClassDocker, Reason: "the Docker Engine did not answer"}}, r.NotLookedAt)
}
