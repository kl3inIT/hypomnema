package dockerreap_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/dockerreap"
	"github.com/kl3inIT/hypomnema/internal/node/dockerreap/dockertest"
)

func labels(node, id string) map[string]string {
	return map[string]string{dockerreap.LabelNode: node, dockerreap.LabelDispatch: id}
}

func TestRemoveTakesOnlyTheDispatchsOwnObjects(t *testing.T) {
	t.Parallel()

	engine := dockertest.Start(t)
	setup := dockerreap.Setup{Socket: engine.Socket, Node: "/home/n"}
	reaper := setup.Reaper(nil)

	mine := engine.AddContainer(labels("/home/n", "dsp_1"), 10, 100)
	anon := engine.VolumesOf(mine)[0]
	myNet := engine.AddNetwork(labels("/home/n", "dsp_1"))
	engine.AddVolume("mydata", labels("/home/n", "dsp_1"), 50)

	owners := engine.AddContainer(map[string]string{"com.docker.compose.project": "secondbite"}, 10, 100)
	ownersVolume := engine.VolumesOf(owners)[0]
	engine.AddVolume("pgdata", nil, 50)
	ownersNet := engine.AddNetwork(nil)
	another := engine.AddContainer(labels("/home/n", "dsp_2"), 10, 0)
	otherNode := engine.AddContainer(labels("/home/other", "dsp_1"), 10, 0)

	done, err := reaper.Remove(t.Context(), "dsp_1")
	require.NoError(t, err)
	assert.Equal(t, dockerreap.Usage{Containers: 1, Networks: 1, Volumes: 1}, done)

	assert.False(t, engine.HasContainer(mine))
	assert.False(t, engine.HasVolume(anon), "the container's anonymous volume goes with it")
	assert.False(t, engine.HasNetwork(myNet))
	assert.False(t, engine.HasVolume("mydata"), "a volume the Dispatch created goes")

	assert.True(t, engine.HasContainer(owners), "an unlabeled container stays")
	assert.True(t, engine.HasVolume(ownersVolume))
	assert.True(t, engine.HasVolume("pgdata"))
	assert.True(t, engine.HasNetwork(ownersNet))
	assert.True(t, engine.HasContainer(another), "another Dispatch's container stays")
	assert.True(t, engine.HasContainer(otherNode), "another node's container stays")
}

func TestUsageCountsLayersAndVolumesByDispatch(t *testing.T) {
	t.Parallel()

	engine := dockertest.Start(t)
	reaper := dockerreap.Setup{Socket: engine.Socket, Node: "/home/n"}.Reaper(nil)

	engine.AddContainer(labels("/home/n", "dsp_1"), 10, 100)
	engine.AddVolume("mydata", labels("/home/n", "dsp_1"), 50)
	engine.AddNetwork(labels("/home/n", "dsp_1"))
	engine.AddContainer(labels("/home/n", "dsp_2"), 7, 0)
	engine.AddContainer(nil, 1000, 1000)

	usage, err := reaper.Usage(t.Context())
	require.NoError(t, err)
	require.Len(t, usage, 2)
	assert.Equal(t, dockerreap.Usage{Containers: 1, Networks: 1, Volumes: 1, Bytes: 160}, *usage["dsp_1"])
	assert.Equal(t, dockerreap.Usage{Containers: 1, Bytes: 7}, *usage["dsp_2"])
}

func TestAnEngineThatDoesNotAnswerIsOff(t *testing.T) {
	t.Setenv("DOCKER_HOST", "unix:///nonexistent/docker.sock")

	setup := dockerreap.Probe(t.Context(), "/home/n")
	assert.False(t, setup.On())
	assert.NotEmpty(t, setup.Reason)
	assert.Nil(t, setup.Reaper(nil))
}

func TestATCPDockerHostIsOff(t *testing.T) {
	t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:2375")

	setup := dockerreap.Probe(t.Context(), "/home/n")
	assert.False(t, setup.On())
	assert.NotEmpty(t, setup.Reason)
}
