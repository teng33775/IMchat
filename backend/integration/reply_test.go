package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"chat-app/internal/model"
	"chat-app/internal/repository"
	"chat-app/pkg/config"
)

func TestReplyTimelineIntegration(t *testing.T) {
	server := os.Getenv("IMCHAT_TEST_SERVER")
	if server == "" {
		t.Skip("set IMCHAT_TEST_SERVER to run the two-instance reply and receipt test")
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
	const aPort, bPort = 18087, 18088
	const aURL, bURL = "http://127.0.0.1:18087", "http://127.0.0.1:18088"
	sender := startServer(t, server, cfgPath, aPort, "-dispatch=false")
	startServer(t, server, cfgPath, bPort, "-dispatch=false")
	prefix := fmt.Sprintf("reply%d", time.Now().UnixNano())
	alice := createAccount(t, aURL, prefix+"a")
	bob := createAccount(t, bURL, prefix+"b")
	other := createAccount(t, bURL, prefix+"c")
	bobSocket := openSocket(t, bPort, bob.Token)

	msg := postMessage(t, aURL, alice.Token, map[string]any{"receiver_id": bob.User.ID, "content": "first message"})
	path := fmt.Sprintf("/api/messages/%d", msg.ID)
	timelinePath := path + "/timeline"
	var stage repository.DeliveryTimeline
	mustCall(t, aURL, "GET", timelinePath, alice.Token, nil, 200, &stage)
	if stage.MessageID != msg.ID || stage.SavedAt.IsZero() || stage.Dispatched ||
		stage.RecipientCount != 1 || stage.DeliveredCount != 0 || stage.ReadCount != 0 {
		t.Fatalf("message should be only saved: %+v", stage)
	}
	mustCall(t, bURL, "GET", timelinePath, bob.Token, nil, 404, nil)
	mustCall(t, bURL, "GET", path, other.Token, nil, 404, nil)
	mustCall(t, bURL, "GET", path, bob.Token, nil, 200, nil)
	requireNoLiveMessage(t, bobSocket.events, msg.ID)
	stopServer(sender)
	startServer(t, server, cfgPath, aPort)
	waitLiveMessage(t, bobSocket.events, msg.ID)
	receipt := map[string]any{"message_ids": []uint{msg.ID}}
	mustCall(t, bURL, "POST", "/api/messages/receipts", other.Token, receipt, 200, nil)
	mustCall(t, aURL, "GET", timelinePath, alice.Token, nil, 200, &stage)
	if !stage.Dispatched || stage.DispatchedAt == nil || stage.DeliveredCount != 0 || stage.ReadCount != 0 {
		t.Fatalf("message should be dispatched only: %+v", stage)
	}
	mustCall(t, bURL, "POST", "/api/messages/receipts", bob.Token, receipt, 200, nil)
	mustCall(t, aURL, "GET", timelinePath, alice.Token, nil, 200, &stage)
	if stage.DeliveredCount != 1 || stage.FirstDeliveredAt == nil || stage.ReadCount != 0 {
		t.Fatalf("message should have a delivery receipt: %+v", stage)
	}
	firstDelivery := *stage.FirstDeliveredAt
	mustCall(t, aURL, "POST", "/api/messages/receipts", bob.Token, receipt, 200, nil)
	mustCall(t, bURL, "PATCH", path+"/read", bob.Token, nil, 200, nil)
	mustCall(t, aURL, "GET", timelinePath, alice.Token, nil, 200, &stage)
	if stage.DeliveredCount != 1 || stage.ReadCount != 1 || stage.FirstReadAt == nil ||
		stage.FirstDeliveredAt == nil || !stage.FirstDeliveredAt.Equal(firstDelivery) ||
		stage.DispatchedAt.Before(stage.SavedAt) || firstDelivery.Before(*stage.DispatchedAt) ||
		stage.FirstReadAt.Before(firstDelivery) {
		t.Fatalf("wrong timestamps or a duplicated receipt: %+v", stage)
	}
	t.Log("saved, dispatched, delivery and read stages verified; recipient authorization and repeated receipts verified")

	reply := postMessage(t, bURL, bob.Token, map[string]any{
		"receiver_id": alice.User.ID, "content": "text reply", "reply_to_id": msg.ID,
	})
	if reply.Quote == nil || reply.Quote.ID != msg.ID || reply.Quote.Excerpt != "first message" {
		t.Fatalf("missing text quote: %+v", reply)
	}
	mustCall(t, aURL, "POST", "/api/messages", alice.Token, map[string]any{
		"receiver_id": other.User.ID, "content": "wrong conversation", "reply_to_id": msg.ID,
	}, 400, nil)
	mustCall(t, aURL, "POST", "/api/messages", alice.Token, map[string]any{
		"receiver_id": bob.User.ID, "content": "text has no time anchor", "reply_to_id": msg.ID, "reply_at_ms": 0,
	}, 400, nil)
	var room model.Room
	mustCall(t, aURL, "POST", "/api/rooms", alice.Token, map[string]string{"name": "Quote scope"}, 201, &room)
	mustCall(t, aURL, "POST", "/api/messages", alice.Token, map[string]any{
		"room_id": room.ID, "content": "cannot quote private message in room", "reply_to_id": msg.ID,
	}, 400, nil)

	voice := uploadBlob(t, aURL, alice.Token, "reply-source?kind=voice&duration_ms=1000", "audio/wav", testWAV(), 200)
	source := postMessage(t, aURL, alice.Token, map[string]any{
		"receiver_id": bob.User.ID, "type": "voice", "attachment_id": voice.ID,
	})
	waitFrame(t, bobSocket.events, "message", source.ID)
	anchor := map[string]any{
		"receiver_id": alice.User.ID, "content": "listen here", "client_msg_id": "voice-anchor",
		"reply_to_id": source.ID, "reply_at_ms": 650,
	}
	aliceSocket := openSocket(t, aPort, alice.Token)
	saved := postMessage(t, bURL, bob.Token, anchor)
	live := waitFrame(t, aliceSocket.events, "message", saved.ID)
	if live.Data.ReplyAtMS == nil || *live.Data.ReplyAtMS != 650 || live.Data.Quote == nil || live.Data.Quote.ID != source.ID {
		t.Fatalf("cross-instance delivery lost audio anchor: %+v", live)
	}
	var history struct{ Items []model.Message }
	mustCall(t, bURL, "GET", fmt.Sprintf("/api/messages?target_id=%d&before_id=0&page_size=2", alice.User.ID), bob.Token, nil, 200, &history)
	if len(history.Items) != 2 || history.Items[0].ReplyAtMS == nil || *history.Items[0].ReplyAtMS != 650 ||
		history.Items[0].Quote == nil || history.Items[0].Quote.ID != source.ID {
		t.Fatalf("history lost the quote or anchor: %+v", history)
	}
	if duplicate := postMessage(t, aURL, bob.Token, anchor); duplicate.ID != saved.ID {
		t.Fatal("retry did not return the original reply")
	}
	anchor["reply_at_ms"] = 0
	mustCall(t, aURL, "POST", "/api/messages", bob.Token, anchor, 409, nil)
	anchor["client_msg_id"] = "voice-at-zero"
	atZero := postMessage(t, bURL, bob.Token, anchor)
	if atZero.ReplyAtMS == nil || *atZero.ReplyAtMS != 0 {
		t.Fatal("zero is a valid audio anchor")
	}
	anchor["client_msg_id"], anchor["reply_at_ms"] = "out-of-range", 1000
	mustCall(t, aURL, "POST", "/api/messages", bob.Token, anchor, 400, nil)
	t.Log("reply permissions, persisted text quotes, live audio anchors, valid zero and idempotent retries verified")
}
