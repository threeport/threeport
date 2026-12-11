package util

import (
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	kubernetesworkload_notif "github.com/threeport/threeport/internal/kubernetes-workload/notif"
)

// runBroker starts a JetStream server on this machine and returns a
// connection to it.
func runBroker(t *testing.T) *nats.Conn {
	t.Helper()

	srv, err := server.NewServer(&server.Options{
		Host:      "127.0.0.1",
		Port:      -1,
		JetStream: true,
		StoreDir:  t.TempDir(),
		NoLog:     true,
		NoSigs:    true,
	})
	require.NoError(t, err)
	go srv.Start()
	t.Cleanup(srv.Shutdown)
	require.True(t, srv.ReadyForConnections(10*time.Second))

	conn, err := nats.Connect(srv.ClientURL())
	require.NoError(t, err)
	t.Cleanup(conn.Close)

	return conn
}

// TestTheAPIServerStartsOnStreamsAnEarlierImageStored covers an image tag
// upgrade: the new API server starts against the streams the previous image
// created, and one of them lists other subjects than this image does.  NATS
// refuses to create a stream whose name is stored with another configuration,
// and the API server exited on that error, so the upgrade did not finish.
func TestTheAPIServerStartsOnStreamsAnEarlierImageStored(t *testing.T) {
	conn := runBroker(t)
	js, err := conn.JetStream()
	require.NoError(t, err)

	// the stream as an earlier image left it: without the subjects this image
	// adds, with one this image no longer lists, and holding a notification
	const dropped = "kubernetesWorkloadRetired.create"
	_, err = js.AddStream(&nats.StreamConfig{
		Name: kubernetesworkload_notif.KubernetesWorkloadStreamName,
		Subjects: append(
			append(
				kubernetesworkload_notif.GetKubernetesWorkloadDefinitionSubjects(),
				kubernetesworkload_notif.GetKubernetesWorkloadInstanceSubjects()...,
			),
			dropped,
		),
		Replicas: 1,
	})
	require.NoError(t, err)
	_, err = js.Publish(kubernetesworkload_notif.KubernetesWorkloadInstanceCreateSubject, []byte("pending"))
	require.NoError(t, err)

	_, err = InitJetStream(conn, 1)
	require.NoError(t, err, "the API server must start on a stream an earlier image stored")

	info, err := js.StreamInfo(kubernetesworkload_notif.KubernetesWorkloadStreamName)
	require.NoError(t, err)
	assert.ElementsMatch(t, kubernetesworkload_notif.GetKubernetesWorkloadSubjects(), info.Config.Subjects,
		"the stream takes this image's subjects")
	assert.Contains(t, info.Config.Subjects, kubernetesworkload_notif.KubernetesWorkloadDiffCreateSubject)
	assert.NotContains(t, info.Config.Subjects, dropped, "a subject this image no longer lists is removed")
	assert.Equal(t, uint64(1), info.State.Msgs, "the stream is updated, not recreated, so it keeps its notifications")

	// a restart of the same image finds every stream as it stores it
	_, err = InitJetStream(conn, 1)
	require.NoError(t, err)
	again, err := js.StreamInfo(kubernetesworkload_notif.KubernetesWorkloadStreamName)
	require.NoError(t, err)
	assert.Equal(t, info.Config.Subjects, again.Config.Subjects)
	assert.Equal(t, uint64(1), again.State.Msgs)
}
