package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"enter-the-gungeon/server-battle/internal/protocol"
)

func TestCORSPreflightRoomCreationAndWSHandshake(t *testing.T) {
	bs := NewBattleServer(Config{
		TicketSecret:       "test-secret",
		CORSAllowedOrigins: "*",
	})
	ts := httptest.NewServer(bs.Handler())
	defer ts.Close()

	// 1) CORS preflight
	req, _ := http.NewRequest(http.MethodOptions, ts.URL+"/battle/rooms", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusNoContent || resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("unexpected CORS preflight response: %d %v", resp.StatusCode, resp.Header)
	}
	resp.Body.Close()

	// 2) Create room with custom 6-char template (clamped server-side)
	createBody, _ := json.Marshal(protocol.CreateRoomRequest{
		HostAccountID: "acc_host",
		MaxPlayers:    4,
		ThemeID:       "spring_red_lantern",
		Template: protocol.PveTemplateConfig{
			Code:         "GUNG88",
			Name:         "招财爆竹试炼",
			Personality:  "trickster",
			EnemyHPScale: 0.2, // below lower bound -> clamped to 0.6
		},
	})
	resp2, err := http.Post(ts.URL+"/battle/rooms", "application/json", bytes.NewReader(createBody))
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	var created protocol.CreateRoomResponse
	if err := json.NewDecoder(resp2.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if !created.OK || created.RoomID == "" || created.Template.EnemyHPScale != 0.6 {
		t.Fatalf("unexpected room create response: %+v", created)
	}

	// 3) Sign ticket and verify via endpoint
	ticket, err := protocol.SignTicket(protocol.TicketPayload{
		AccountID: "acc_host",
		Nickname:  "道长一号",
		RoomID:    created.RoomID,
		Role:      "host",
		SkinID:    "dao_spring_default",
		PetID:     "pet_fortune_toad_free",
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}, "test-secret")
	if err != nil {
		t.Fatal(err)
	}
	vResp, err := http.Post(ts.URL+"/battle/tickets/verify", "application/json", strings.NewReader(`{"ticket":"`+ticket+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if vResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on ticket verify, got %d", vResp.StatusCode)
	}
	vResp.Body.Close()

	// 4) Raw WebSocket handshake test
	rawAddr := strings.TrimPrefix(ts.URL, "http://")
	conn, err := http.DefaultTransport.(*http.Transport).DialContext(t.Context(), "tcp", rawAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	wsReq := "GET /ws?room_id=" + created.RoomID + "&ticket=" + ticket + " HTTP/1.1\r\n" +
		"Host: " + rawAddr + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(wsReq)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("expected 101 Switching Protocols, got %q err=%v", statusLine, err)
	}
}
