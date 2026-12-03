package integration

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"chat-app/internal/model"
	"chat-app/pkg/config"
)

func TestMediaIntegration(t *testing.T) {
	server := os.Getenv("IMCHAT_TEST_SERVER")
	if server == "" {
		t.Skip("set IMCHAT_TEST_SERVER to run the two-instance media test")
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
	const aPort, bPort = 18083, 18084
	const aURL, bURL = "http://127.0.0.1:18083", "http://127.0.0.1:18084"
	startServer(t, server, cfgPath, aPort)
	startServer(t, server, cfgPath, bPort, "-dispatch=false")
	prefix := fmt.Sprintf("media%d", time.Now().UnixNano())
	alice := createAccount(t, aURL, prefix+"a")
	bob := createAccount(t, bURL, prefix+"b")
	stranger := createAccount(t, bURL, prefix+"c")
	receiver := openSocket(t, bPort, bob.Token)

	original := image.NewNRGBA(image.Rect(0, 0, 900, 500))
	original.Set(10, 10, color.NRGBA{R: 255, A: 255})
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, original); err != nil {
		t.Fatal(err)
	}
	picture := uploadBlob(t, aURL, alice.Token, "image-first?kind=image", "image/png", encoded.Bytes(), 200)
	retry := uploadBlob(t, bURL, alice.Token, "image-first?kind=image", "image/png", encoded.Bytes(), 200)
	if picture.ID == 0 || retry.ID != picture.ID || picture.MIME != "image/png" {
		t.Fatalf("upload retry did not return the original attachment: %+v %+v", picture, retry)
	}
	uploadBlob(t, aURL, alice.Token, "image-first?kind=image", "image/png", []byte("changed"), 409)
	uploadBlob(t, aURL, alice.Token, "bad-picture?kind=image", "image/png", []byte("fake PNG"), 415)
	picturePath := fmt.Sprintf("/api/attachments/%d", picture.ID)
	binaryRequest(t, bURL, "GET", picturePath, bob.Token, "", nil, "", 404)
	mustCall(t, bURL, "POST", "/api/messages", bob.Token, map[string]any{
		"receiver_id": alice.User.ID, "type": "image", "attachment_id": picture.ID,
	}, 422, nil)

	pictureMessage := map[string]any{
		"receiver_id": bob.User.ID, "attachment_id": picture.ID, "type": "image", "client_msg_id": "image-first",
	}
	sent := postMessage(t, aURL, alice.Token, pictureMessage)
	event := waitFrame(t, receiver.events, "message", sent.ID)
	if event.Data.Attachment == nil || event.Data.Attachment.ID != picture.ID {
		t.Fatalf("live message did not contain attachment metadata: %+v", event.Data)
	}
	if duplicate := postMessage(t, bURL, alice.Token, pictureMessage); duplicate.ID != sent.ID {
		t.Fatal("sending after a lost response created another message")
	}
	requireNoMessage(t, receiver.events, sent.ID)
	pictureMessage["client_msg_id"] = "a-different-send"
	mustCall(t, bURL, "POST", "/api/messages", alice.Token, pictureMessage, 422, nil)
	binaryRequest(t, bURL, "GET", picturePath, stranger.Token, "", nil, "", 404)
	file, headers := binaryRequest(t, bURL, "GET", picturePath, bob.Token, "", nil, "", 200)
	if !bytes.Equal(file, encoded.Bytes()) || headers.Get("Content-Type") != "image/png" {
		t.Fatal("the recipient did not retrieve the original PNG")
	}
	thumb, _ := binaryRequest(t, bURL, "GET", picturePath+"/thumbnail", bob.Token, "", nil, "", 200)
	info, err := png.DecodeConfig(bytes.NewReader(thumb))
	if err != nil || info.Width != 480 || info.Height != 266 {
		t.Fatalf("unexpected thumbnail: %+v, %v", info, err)
	}
	t.Log("image retry, single message/attachment, private access and thumbnail verified across instances")

	var room model.Room
	mustCall(t, aURL, "POST", "/api/rooms", alice.Token, map[string]string{"name": "Voice test"}, 201, &room)
	roomPath := fmt.Sprintf("/api/rooms/%d", room.ID)
	mustCall(t, bURL, "POST", roomPath+"/join", bob.Token, nil, 200, nil)
	voiceBytes := testWAV()
	voice := uploadBlob(t, aURL, alice.Token, "voice-first?kind=voice&duration_ms=1000", "audio/wav", voiceBytes, 200)
	uploadBlob(t, aURL, alice.Token, "bad-voice?kind=voice&duration_ms=1000", "audio/webm", voiceBytes, 415)
	group := postMessage(t, aURL, alice.Token, map[string]any{
		"room_id": room.ID, "attachment_id": voice.ID, "type": "voice", "client_msg_id": "voice-first",
	})
	voiceEvent := waitFrame(t, receiver.events, "message", group.ID)
	if voiceEvent.Data.Attachment == nil || voiceEvent.Data.Attachment.DurationMS != 1000 {
		t.Fatalf("voice duration missing from event: %+v", voiceEvent.Data)
	}
	voicePath := fmt.Sprintf("/api/attachments/%d", voice.ID)
	part, headers := binaryRequest(t, bURL, "GET", voicePath, bob.Token, "", nil, "bytes=0-15", 206)
	if !bytes.Equal(part, voiceBytes[:16]) || headers.Get("Content-Type") != "audio/wav" {
		t.Fatal("voice range response did not contain the expected bytes")
	}
	var history struct{ Items []model.Message }
	mustCall(t, bURL, "GET", fmt.Sprintf("/api/messages?room_id=%d&before_id=0", room.ID), bob.Token, nil, 200, &history)
	if len(history.Items) != 1 || history.Items[0].Attachment == nil || history.Items[0].Attachment.ID != voice.ID {
		t.Fatalf("history did not include saved voice attachment: %+v", history)
	}
	mustCall(t, bURL, "DELETE", roomPath+"/leave", bob.Token, nil, 200, nil)
	binaryRequest(t, bURL, "GET", voicePath, bob.Token, "", nil, "", 404)
	t.Log("voice duration, byte ranges, history metadata and access revoked after leaving room verified")
}

func testWAV() []byte {
	var wav bytes.Buffer
	wav.WriteString("RIFF")
	binary.Write(&wav, binary.LittleEndian, uint32(36+16000))
	wav.WriteString("WAVEfmt ")
	binary.Write(&wav, binary.LittleEndian, uint32(16))
	binary.Write(&wav, binary.LittleEndian, []uint16{1, 1})
	binary.Write(&wav, binary.LittleEndian, []uint32{8000, 16000})
	binary.Write(&wav, binary.LittleEndian, []uint16{2, 16})
	wav.WriteString("data")
	binary.Write(&wav, binary.LittleEndian, uint32(16000))
	wav.Write(make([]byte, 16000))
	return wav.Bytes()
}

func uploadBlob(t *testing.T, base, token, key, mime string, data []byte, status int) model.Attachment {
	t.Helper()
	response, _ := binaryRequest(t, base, "PUT", "/api/attachments/"+key, token, mime, data, "", status)
	var envelope struct{ Data model.Attachment }
	if status == 200 {
		if err := json.Unmarshal(response, &envelope); err != nil {
			t.Fatal(err)
		}
	}
	return envelope.Data
}

func binaryRequest(t *testing.T, base, method, path, token, mime string, data []byte, bounds string, status int) ([]byte, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, base+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if mime != "" {
		req.Header.Set("Content-Type", mime)
	}
	if bounds != "" {
		req.Header.Set("Range", bounds)
	}
	res, err := testHTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != status {
		t.Fatalf("%s %s: expected HTTP %d, got %d %s", method, path, status, res.StatusCode, body)
	}
	return body, res.Header
}
