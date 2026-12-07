package nodeapi

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #2287): what a worker's scope used comes with its end report and is recorded on its Dispatch; a
// value the node could not read, such as memory.peak on a kernel before 5.19, is recorded as nothing; a node before
// issue #2287 sends no resources, and its report still ends the Dispatch with nothing recorded.
func TestTheEndReportRecordsWhatTheWorkerUsed(t *testing.T) {
	t.Parallel()

	n := func(v int64) *int64 { return &v }
	for _, tc := range []struct {
		name string
		end  func(id string) nodeproto.Report
		peak *int64
		cpu  *int64
		user *int64
		sys  *int64
	}{
		{
			name: "a finish with the peak and the CPU time",
			end: func(id string) nodeproto.Report {
				return nodeproto.Report{Kind: nodeproto.ReportFinished, DispatchID: id, Epoch: 1,
					Payload: payload(t, nodeproto.Finished{
						Summary: "done", Exit: nodeproto.Exit{Kind: "exited"},
						Resources: &nodeproto.Resources{
							MemoryPeakBytes: n(2899102720), CPUUsec: n(9123456), CPUUserUsec: n(7000000),
							CPUSystemUsec: n(2123456),
						},
					})}
			},
			peak: n(2899102720), cpu: n(9123456), user: n(7000000), sys: n(2123456),
		},
		{
			name: "an exit without memory.peak",
			end: func(id string) nodeproto.Report {
				return nodeproto.Report{Kind: nodeproto.ReportExited, DispatchID: id, Epoch: 1,
					Payload: payload(t, nodeproto.Exited{Confirmed: true, Resources: &nodeproto.Resources{CPUUsec: n(42)}})}
			},
			cpu: n(42),
		},
		{
			name: "a node before issue #2287",
			end: func(id string) nodeproto.Report {
				return nodeproto.Report{Kind: nodeproto.ReportFinished, DispatchID: id, Epoch: 1,
					Payload: json.RawMessage(`{"summary":"done","exit":{"kind":"exited","code":0}}`)}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := newPlane(t)
			conn := p.connect()
			task := p.task()

			var offer nodeproto.Offer
			require.NoError(t, json.Unmarshal(p.next(conn, nodeproto.TypeOffer).Payload, &offer))
			ack := p.report(conn, nodeproto.Report{Kind: nodeproto.ReportAccept, DispatchID: offer.DispatchID})
			require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)
			ack = p.report(conn, nodeproto.Report{
				Kind: nodeproto.ReportStarted, DispatchID: offer.DispatchID, Epoch: 1,
				Payload: payload(t, nodeproto.Started{ProcessRef: "shim:42"}),
			})
			require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)

			ack = p.report(conn, tc.end(offer.DispatchID))
			require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)

			d, err := p.svc.LatestDispatch(t.Context(), task.ID)
			require.NoError(t, err)
			assert.NotEqual(t, orchestration.DispatchRunning, d.Status, "the end report ended it")
			assert.Equal(t, tc.peak, d.Used.MemoryPeakBytes)
			assert.Equal(t, tc.cpu, d.Used.CPUUsec)
			assert.Equal(t, tc.user, d.Used.CPUUserUsec)
			assert.Equal(t, tc.sys, d.Used.CPUSystemUsec)
		})
	}
}
