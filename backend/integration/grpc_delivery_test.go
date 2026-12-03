package integration

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"chat-app/internal/deliveryrpc"
	"chat-app/internal/deliveryrpc/deliverypb"
	"chat-app/internal/repository"
	"chat-app/pkg/config"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestGRPCDeliveryResume(t *testing.T) {
	gateway, worker := os.Getenv("IMCHAT_TEST_SERVER"), os.Getenv("IMCHAT_TEST_DELIVERY_SERVER")
	if gateway == "" || worker == "" {
		t.Skip("set both server executable paths to run the gRPC integration test")
	}
	path, err := filepath.Abs("../config/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	requireIsolatedConfig(t, cfg)

	const senderPort, receiverPort = 18096, 18097
	const senderURL = "http://127.0.0.1:18096"
	const receiverURL = "http://127.0.0.1:18097"
	const deliveryAddr = "127.0.0.1:19090"
	grpcFlag := "-delivery-grpc=" + deliveryAddr
	// Keep a dispatcher on the sender gateway so events get sequence numbers
	// while the gRPC worker is down. Both gateways still receive via gRPC only.
	startServer(t, gateway, path, senderPort, grpcFlag)
	startServer(t, gateway, path, receiverPort, "-dispatch=false", grpcFlag)
	delivery := startGRPCWorker(t, worker, path, deliveryAddr)
	checkGRPCAuth(t, deliveryAddr)
	prefix := fmt.Sprintf("grpc%d", time.Now().UnixNano())
	alice := createAccount(t, senderURL, prefix+"a")
	bob := createAccount(t, receiverURL, prefix+"b")
	receiver := openSocket(t, receiverPort, bob.Token)
	send := func(text string) uint {
		return postMessage(t, senderURL, alice.Token, map[string]any{
			"receiver_id": bob.User.ID, "content": text,
		}).ID
	}
	first := send("connected")
	if event := waitLiveMessage(t, receiver.events, first); event.NotificationID == 0 {
		t.Fatal("gRPC did not preserve the recipient's notification ID")
	}

	stopServer(delivery)
	second, third := send("while disconnected"), send("queued next")
	for _, id := range []uint{second, third} {
		deadline := time.Now().Add(5 * time.Second)
		for {
			var stage repository.DeliveryTimeline
			mustCall(t, senderURL, "GET", fmt.Sprintf("/api/messages/%d/timeline", id), alice.Token, nil, 200, &stage)
			if stage.Dispatched {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("outbox entry %d was not sequenced during the gRPC outage", id)
			}
			time.Sleep(40 * time.Millisecond)
		}
	}
	requireNoLiveMessage(t, receiver.events, second)
	startGRPCWorker(t, worker, path, deliveryAddr)
	for _, want := range []uint{second, third} {
		if got := nextLiveDelivery(t, receiver.events); got != want {
			t.Fatalf("stream resumed with message %d, want %d", got, want)
		}
	}
	requireNoLiveMessage(t, receiver.events, second)
	requireNoLiveMessage(t, receiver.events, third)
	t.Log("two gateways resumed an interrupted gRPC stream on the same WebSocket with no duplicate live events")
}

func checkGRPCAuth(t *testing.T, addr string) {
	t.Helper()
	conn, err := deliveryrpc.Dial(addr, "incorrect-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	stream, err := deliverypb.NewDeliveryServiceClient(conn).Subscribe(ctx, &deliverypb.SubscribeRequest{})
	if err == nil {
		_, err = stream.Recv()
	}
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unexpected response to incorrect gRPC credentials: %v", err)
	}
}

func nextLiveDelivery(t *testing.T, events <-chan testFrame) uint {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case frame, ok := <-events:
			if !ok {
				t.Fatal("WebSocket closed during gRPC resume")
			}
			if frame.Type == "message" && !frame.Offline {
				return frame.Data.ID
			}
		case <-timer.C:
			t.Fatal("timed out waiting for the next gRPC delivery")
		}
	}
}

func startGRPCWorker(t *testing.T, exe, path, addr string) *exec.Cmd {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "delivery.log")
	output, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-config", path, "-listen", addr)
	cmd.Stdout, cmd.Stderr = output, output
	err = cmd.Start()
	output.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopServer(cmd) })
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			return cmd
		}
		time.Sleep(50 * time.Millisecond)
	}
	outputBytes, _ := os.ReadFile(logPath)
	t.Fatalf("gRPC delivery worker not ready: %s", outputBytes)
	return nil
}
