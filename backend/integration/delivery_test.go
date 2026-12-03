package integration

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"chat-app/internal/model"
	"chat-app/pkg/config"

	"github.com/go-sql-driver/mysql"
	"github.com/gorilla/websocket"
)

type testAccount struct {
	Token string
	User  struct{ ID uint }
}

type testFrame struct {
	Type           string
	NotificationID uint `json:"notification_id"`
	Offline        bool
	Data           model.Message
}

var testHTTP = &http.Client{Timeout: 5 * time.Second}

// TestDeliveryIntegration uses a disposable MySQL database and Redis namespace,
// configured via the same environment variables as the server.
func TestDeliveryIntegration(t *testing.T) {
	current, previous := os.Getenv("IMCHAT_TEST_SERVER"), os.Getenv("IMCHAT_TEST_PREVIOUS_SERVER")
	if current == "" {
		t.Skip("set IMCHAT_TEST_SERVER to run the two-instance delivery test")
	}
	var legacyArgs []string
	if previous == "" {
		previous = current
		legacyArgs = []string{"-dispatch=false"}
		t.Log("IMCHAT_TEST_PREVIOUS_SERVER unset; seeding keyless messages with the current binary")
	}
	cfgPath, err := filepath.Abs("../config/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	requireIsolatedConfig(t, cfg)

	const senderPort, receiverPort = 18081, 18082
	const senderURL = "http://127.0.0.1:18081"
	const receiverURL = "http://127.0.0.1:18082"
	prefix := fmt.Sprintf("it%d", time.Now().UnixNano())
	legacy := startServer(t, previous, cfgPath, senderPort, legacyArgs...)
	alice := createAccount(t, senderURL, prefix+"a")
	bob := createAccount(t, senderURL, prefix+"b")
	older := postMessage(t, senderURL, alice.Token, map[string]any{"receiver_id": bob.User.ID, "content": "legacy old"})
	newer := postMessage(t, senderURL, alice.Token, map[string]any{"receiver_id": bob.User.ID, "content": "legacy new"})
	stopServer(legacy)

	sender := startServer(t, current, cfgPath, senderPort)
	startServer(t, current, cfgPath, receiverPort, "-dispatch=false")
	receiver := openSocket(t, receiverPort, bob.Token)

	sqlConfig := mysql.NewConfig()
	sqlConfig.Net = "tcp"
	sqlConfig.Addr = fmt.Sprintf("%s:%d", cfg.Database.Host, cfg.Database.Port)
	sqlConfig.User, sqlConfig.Passwd, sqlConfig.DBName = cfg.Database.User, cfg.Database.Password, cfg.Database.DBName
	sqlConfig.Timeout, sqlConfig.ReadTimeout, sqlConfig.WriteTimeout = 3*time.Second, 5*time.Second, 5*time.Second
	db, err := sql.Open("mysql", sqlConfig.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	block, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer block.Rollback()
	var last uint64
	if err := block.QueryRowContext(ctx, "SELECT `last` FROM delivery_sequences WHERE id = 1 FOR UPDATE").Scan(&last); err != nil {
		t.Fatal(err)
	}

	payload := map[string]any{"receiver_id": bob.User.ID, "content": "blocked dispatch", "client_msg_id": "duplicate-request"}
	ids := make(chan uint, 20)
	failures := make(chan error, 20)
	var simultaneous sync.WaitGroup
	for i := 0; i < cap(ids); i++ {
		simultaneous.Add(1)
		go func() {
			defer simultaneous.Done()
			base := senderURL
			if i%2 == 0 {
				base = receiverURL
			}
			var msg model.Message
			if err := call(base, "POST", "/api/messages", alice.Token, payload, 200, &msg); err != nil {
				failures <- err
				return
			}
			ids <- msg.ID
		}()
	}
	simultaneous.Wait()
	close(ids)
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	if t.Failed() {
		t.FailNow()
	}
	id := <-ids
	for duplicate := range ids {
		if id == 0 || duplicate != id {
			t.Fatalf("duplicate request returned %d and %d", id, duplicate)
		}
	}
	conflict := map[string]any{"receiver_id": bob.User.ID, "content": "different content", "client_msg_id": "duplicate-request"}
	mustCall(t, senderURL, "POST", "/api/messages", alice.Token, conflict, 409, nil)

	var count, notices, pending int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM messages WHERE sender_id = ? AND client_message_id = ?", alice.User.ID, "duplicate-request").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM notifications WHERE message_id = ? AND user_id = ?", id, bob.User.ID).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM delivery_outboxes WHERE message_id = ? AND sequence IS NULL", id).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if count != 1 || notices != 1 || pending != 1 {
		t.Fatalf("expected one message, notice and pending delivery, got %d, %d, %d", count, notices, pending)
	}
	stopServer(sender)
	if err := block.Rollback(); err != nil {
		t.Fatal(err)
	}
	requireNoLiveMessage(t, receiver.events, id)
	startServer(t, current, cfgPath, senderPort)
	delivered := waitLiveMessage(t, receiver.events, id)
	if delivered.Offline || delivered.NotificationID == 0 {
		t.Fatalf("expected live delivery on the same receiver connection, got %+v", delivered)
	}
	requireNoMessage(t, receiver.events, id)
	t.Log("20 requests across two instances created one message, notice and outbox; live delivery resumed after restart")

	var history struct {
		Items []model.Message
		Next  *uint `json:"next_before_id"`
	}
	historyPath := fmt.Sprintf("/api/messages?target_id=%d&page_size=2", alice.User.ID)
	mustCall(t, receiverURL, "GET", historyPath+"&before_id=0", bob.Token, nil, 200, &history)
	if history.Next == nil || *history.Next != newer.ID || len(history.Items) != 2 || history.Items[0].ID != id {
		t.Fatalf("unexpected first cursor page: %+v", history)
	}
	latest := postMessage(t, senderURL, alice.Token, map[string]any{"receiver_id": bob.User.ID, "content": "new arrival"})
	waitFrame(t, receiver.events, "message", latest.ID)
	mustCall(t, receiverURL, "GET", fmt.Sprintf("%s&before_id=%d", historyPath, *history.Next), bob.Token, nil, 200, &history)
	if history.Next != nil || len(history.Items) != 1 || history.Items[0].ID != older.ID {
		t.Fatalf("unexpected second cursor page: %+v", history)
	}
	mustCall(t, receiverURL, "GET", historyPath+"&page=1", bob.Token, nil, 200, nil)

	aliceSocket := openSocket(t, senderPort, alice.Token)
	if err := aliceSocket.conn.WriteJSON(map[string]any{
		"type": "message", "to": bob.User.ID, "content": "blocked dispatch", "client_msg_id": "duplicate-request",
	}); err != nil {
		t.Fatal(err)
	}
	waitFrame(t, aliceSocket.events, "message_ack", id)
	requireNoMessage(t, receiver.events, id)
	other := postMessage(t, receiverURL, bob.Token, map[string]any{
		"receiver_id": alice.User.ID, "content": "same key, different sender", "client_msg_id": "duplicate-request",
	})
	waitFrame(t, aliceSocket.events, "message", other.ID)
	t.Log("legacy history, cursor paging across concurrent inserts, WebSocket acknowledgment and sender-scoped keys verified")

	var room model.Room
	mustCall(t, senderURL, "POST", "/api/rooms", alice.Token, map[string]string{"name": "delivery integration"}, 201, &room)
	roomPath := fmt.Sprintf("/api/rooms/%d", room.ID)
	mustCall(t, receiverURL, "POST", roomPath+"/join", bob.Token, nil, 200, nil)
	roomPayload := map[string]any{"room_id": room.ID, "content": "room delivery", "client_msg_id": "room-send"}
	groupMessage := postMessage(t, receiverURL, bob.Token, roomPayload)
	roomEvent := waitFrame(t, aliceSocket.events, "message", groupMessage.ID)
	if roomEvent.NotificationID == 0 || roomEvent.Data.RoomID == nil || *roomEvent.Data.RoomID != room.ID {
		t.Fatalf("wrong cross-instance room delivery: %+v", roomEvent)
	}
	mustCall(t, receiverURL, "DELETE", roomPath+"/leave", bob.Token, nil, 200, nil)
	mustCall(t, receiverURL, "DELETE", roomPath+"/leave", bob.Token, nil, 403, nil)
	mustCall(t, senderURL, "DELETE", roomPath+"/leave", alice.Token, nil, 403, nil)
	mustCall(t, senderURL, "POST", "/api/messages", alice.Token, map[string]any{
		"room_id": room.ID, "content": "forged leave", "type": model.MessageTypeRoomLeave,
	}, 400, nil)
	var roomHistory struct{ Items []model.Message }
	mustCall(t, senderURL, "GET", fmt.Sprintf("/api/messages?room_id=%d&before_id=0", room.ID), alice.Token, nil, 200, &roomHistory)
	if len(roomHistory.Items) != 2 || roomHistory.Items[0].Type != model.MessageTypeRoomLeave ||
		roomHistory.Items[0].SenderID != bob.User.ID || roomHistory.Items[0].Content != prefix+"b 离开了聊天室" {
		t.Fatalf("expected one room-leave system message in history, got %+v", roomHistory.Items)
	}
	leave := waitLiveMessage(t, aliceSocket.events, roomHistory.Items[0].ID)
	if leave.Data.Type != model.MessageTypeRoomLeave || leave.NotificationID != 0 {
		t.Fatalf("expected a live room-leave notice without an unread notification: %+v", leave)
	}
	if replay := postMessage(t, receiverURL, bob.Token, roomPayload); replay.ID != groupMessage.ID {
		t.Fatalf("retry after leaving returned %d instead of %d", replay.ID, groupMessage.ID)
	}
	roomPayload["client_msg_id"] = "new-after-leaving"
	mustCall(t, receiverURL, "POST", "/api/messages", bob.Token, roomPayload, 403, nil)
	requireNoMessage(t, aliceSocket.events, groupMessage.ID)
	t.Log("cross-instance room delivery and room membership checks verified")
}

func startServer(t *testing.T, exe, config string, port int, args ...string) *exec.Cmd {
	t.Helper()
	command := exec.Command(exe, append([]string{"-config", config}, args...)...)
	command.Env = append(os.Environ(),
		fmt.Sprintf("IMCHAT_SERVER_PORT=%d", port), "IMCHAT_SERVER_HOST=127.0.0.1", "IMCHAT_SERVER_MODE=release")
	logPath := filepath.Join(t.TempDir(), "server.log")
	out, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	command.Stdout, command.Stderr = out, out
	err = command.Start()
	out.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopServer(command) })
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if err := call(fmt.Sprintf("http://127.0.0.1:%d", port), "GET", "/health", "", nil, 200, nil); err == nil {
			return command
		}
		time.Sleep(50 * time.Millisecond)
	}
	log, _ := os.ReadFile(logPath)
	t.Fatalf("server on port %d not ready: %s", port, log)
	return nil
}

func stopServer(command *exec.Cmd) {
	if command.ProcessState == nil && command.Process != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
	}
}

func requireIsolatedConfig(t *testing.T, cfg config.Config) {
	t.Helper()
	allowed := (cfg.Database.DBName == "imchat_delivery_it" && cfg.Redis.DB == 13) ||
		(cfg.Database.DBName == "imchat_replies_it" && cfg.Redis.DB == 12)
	if !allowed || cfg.Database.Host != "127.0.0.1" || cfg.Redis.Host != "127.0.0.1" {
		t.Fatal("use a dedicated local database: imchat_delivery_it with Redis DB 13, or imchat_replies_it with Redis DB 12")
	}
}

type testSocket struct {
	conn   *websocket.Conn
	events chan testFrame
}

func openSocket(t *testing.T, port int, token string) testSocket {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws", port), http.Header{"Authorization": {"Bearer " + token}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { close(done); conn.Close() })
	events := make(chan testFrame, 64)
	go func() {
		defer close(events)
		for {
			var frame testFrame
			if conn.ReadJSON(&frame) != nil {
				return
			}
			select {
			case events <- frame:
			case <-done:
				return
			}
		}
	}()
	if err := conn.WriteJSON(map[string]string{"type": "ping"}); err != nil {
		t.Fatal(err)
	}
	waitFrame(t, events, "pong", 0)
	return testSocket{conn, events}
}

func waitFrame(t *testing.T, events <-chan testFrame, kind string, id uint) testFrame {
	t.Helper()
	return waitMatchingFrame(t, events, kind, id, false)
}

func waitLiveMessage(t *testing.T, events <-chan testFrame, id uint) testFrame {
	t.Helper()
	return waitMatchingFrame(t, events, "message", id, true)
}

func waitMatchingFrame(t *testing.T, events <-chan testFrame, kind string, id uint, liveOnly bool) testFrame {
	t.Helper()
	limit := time.NewTimer(5 * time.Second)
	defer limit.Stop()
	for {
		select {
		case frame, ok := <-events:
			if !ok {
				t.Fatal("WebSocket closed before delivery")
			}
			if frame.Type == kind && frame.Data.ID == id && (!liveOnly || !frame.Offline) {
				return frame
			}
		case <-limit.C:
			t.Fatalf("timed out waiting for %s for message %d", kind, id)
		}
	}
}

func requireNoMessage(t *testing.T, events <-chan testFrame, id uint) {
	t.Helper()
	requireNoMatchingMessage(t, events, id, false)
}

func requireNoLiveMessage(t *testing.T, events <-chan testFrame, id uint) {
	t.Helper()
	requireNoMatchingMessage(t, events, id, true)
}

func requireNoMatchingMessage(t *testing.T, events <-chan testFrame, id uint, liveOnly bool) {
	t.Helper()
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case frame, ok := <-events:
			if !ok {
				t.Fatal("receiver connection unexpectedly closed")
			}
			if frame.Type == "message" && frame.Data.ID == id && (!liveOnly || !frame.Offline) {
				t.Fatalf("unexpected delivery of message %d", id)
			}
		case <-timer.C:
			return
		}
	}
}

func createAccount(t *testing.T, base, name string) testAccount {
	t.Helper()
	body := map[string]string{"username": name, "email": name + "@example.test", "password": "delivery-integration-only"}
	mustCall(t, base, "POST", "/api/register", "", body, 201, nil)
	var account testAccount
	mustCall(t, base, "POST", "/api/login", "", body, 200, &account)
	return account
}

func postMessage(t *testing.T, base, token string, body map[string]any) model.Message {
	t.Helper()
	var msg model.Message
	mustCall(t, base, "POST", "/api/messages", token, body, 200, &msg)
	return msg
}

func mustCall(t *testing.T, base, method, path, token string, body any, status int, output any) {
	t.Helper()
	if err := call(base, method, path, token, body, status, output); err != nil {
		t.Fatal(err)
	}
}

func call(base, method, path, token string, body any, status int, output any) error {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequest(method, base+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := testHTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var envelope struct {
		Message string
		Data    json.RawMessage
	}
	if err := json.NewDecoder(res.Body).Decode(&envelope); err != nil {
		return err
	}
	if res.StatusCode != status {
		return fmt.Errorf("%s %s: expected HTTP %d, got %d %s", method, path, status, res.StatusCode, envelope.Message)
	}
	if output != nil {
		return json.Unmarshal(envelope.Data, output)
	}
	return nil
}
