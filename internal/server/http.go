package server

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"enter-the-gungeon/server-battle/internal/ai"
	"enter-the-gungeon/server-battle/internal/game"
	"enter-the-gungeon/server-battle/internal/protocol"
	"enter-the-gungeon/server-battle/internal/ws"
)

type Config struct {
	Addr                  string
	TicketSecret          string
	CORSAllowedOrigins    string
	PlatformCallbackURL   string
	ProvidersConfigPath   string
	WebClientDir          string
	ArtDir                string
	RateLimitIPRPS        float64
	RateLimitAccountRPS   float64
	MaxWSConnsPerIP       int
	MaxWSMessageBytes     int64
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

type RateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*tokenBucket
	rps     float64
	burst   float64
}

func NewRateLimiter(rps float64) *RateLimiter {
	if rps <= 0 {
		rps = 30
	}
	return &RateLimiter{
		buckets: make(map[string]*tokenBucket),
		rps:     rps,
		burst:   rps * 2,
	}
}

func (rl *RateLimiter) Allow(key string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	now := time.Now()
	b, ok := rl.buckets[key]
	if !ok {
		rl.buckets[key] = &tokenBucket{tokens: rl.burst - 1, last: now}
		return true
	}
	elapsed := now.Sub(b.last).Seconds()
	b.tokens += elapsed * rl.rps
	if b.tokens > rl.burst {
		b.tokens = rl.burst
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens -= 1
	return true
}

type BattleServer struct {
	cfg        Config
	slowBrain  *ai.SlowBrain
	ipLimiter  *RateLimiter
	accLimiter *RateLimiter

	mu          sync.Mutex
	rooms       map[string]*game.Room
	ipConnCount map[string]int
	roomSeq     atomic.Int64
}

func NewBattleServer(cfg Config) *BattleServer {
	if cfg.TicketSecret == "" {
		cfg.TicketSecret = "change-me-in-prod"
	}
	if cfg.CORSAllowedOrigins == "" {
		cfg.CORSAllowedOrigins = "*"
	}
	if cfg.MaxWSConnsPerIP <= 0 {
		cfg.MaxWSConnsPerIP = 8
	}
	if cfg.MaxWSMessageBytes <= 0 {
		cfg.MaxWSMessageBytes = 32768
	}
	return &BattleServer{
		cfg:         cfg,
		slowBrain:   ai.NewSlowBrain(cfg.ProvidersConfigPath),
		ipLimiter:   NewRateLimiter(cfg.RateLimitIPRPS),
		accLimiter:  NewRateLimiter(cfg.RateLimitAccountRPS),
		rooms:       make(map[string]*game.Room),
		ipConnCount: make(map[string]int),
	}
}

func (s *BattleServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/battle/rooms", s.handleRooms)
	mux.HandleFunc("/battle/rooms/", s.handleRoomByID)
	mux.HandleFunc("/battle/quickmatch", s.handleQuickMatch)
	mux.HandleFunc("/battle/tickets/verify", s.handleVerifyTicket)
	mux.HandleFunc("/ws", s.handleWS)
	if s.cfg.ArtDir != "" {
		mux.Handle("/art/", http.StripPrefix("/art/", http.FileServer(http.Dir(s.cfg.ArtDir))))
	}
	if s.cfg.WebClientDir != "" {
		fs := http.FileServer(http.Dir(s.cfg.WebClientDir))
		mux.Handle("/", withUnityWebGLHeaders(fs))
	}
	return s.withCORSAndRateLimit(mux)
}

func withUnityWebGLHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.ToLower(r.URL.Path)
		if strings.HasSuffix(p, ".br") {
			w.Header().Set("Content-Encoding", "br")
			switch {
			case strings.HasSuffix(p, ".wasm.br"):
				w.Header().Set("Content-Type", "application/wasm")
			case strings.HasSuffix(p, ".js.br"):
				w.Header().Set("Content-Type", "application/javascript")
			case strings.HasSuffix(p, ".data.br"):
				w.Header().Set("Content-Type", "application/octet-stream")
			}
		} else if strings.HasSuffix(p, ".wasm") {
			w.Header().Set("Content-Type", "application/wasm")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *BattleServer) withCORSAndRateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", s.cfg.CORSAllowedOrigins)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Account-Id, X-Battle-Signature")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		ip := clientIP(r)
		if !s.ipLimiter.Allow(ip) {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "error": "ip_rate_limited"})
			return
		}
		if acc := r.Header.Get("X-Account-Id"); acc != "" && !s.accLimiter.Allow(acc) {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "error": "account_rate_limited"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *BattleServer) handleHealth(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	count := len(s.rooms)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"service":    "server-battle",
		"room_count": count,
	})
}

func (s *BattleServer) handleRooms(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.mu.Lock()
		list := make([]protocol.RoomSummary, 0, len(s.rooms))
		for _, rm := range s.rooms {
			sum := rm.Summary()
			if sum.Status == "waiting" || sum.Status == "running" {
				list = append(list, sum)
			}
		}
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, protocol.RoomListResponse{OK: true, Rooms: list})
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
		return
	}
	var req protocol.CreateRoomRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.CreateRoomResponse{OK: false, Error: "invalid_json"})
		return
	}
	rm := s.createRoomLocked(req)
	writeJSON(w, http.StatusCreated, protocol.CreateRoomResponse{
		OK:           true,
		RoomID:       rm.ID,
		MaxPlayers:   rm.MaxPlayers,
		ThemeID:      rm.ThemeID,
		SharedDLCID:  rm.SharedDLCID,
		TemplateCode: rm.Template.Code,
		Template:     rm.Template,
	})
}

func (s *BattleServer) createRoomLocked(req protocol.CreateRoomRequest) *game.Room {
	roomID := fmt.Sprintf("room_%d_%d", time.Now().Unix()%100000, s.roomSeq.Add(1))
	cb := func(rep protocol.SettlementReport) {
		_ = game.SendSettlementWebhook(s.cfg.PlatformCallbackURL, s.cfg.TicketSecret, rep)
	}
	rm := game.NewRoom(roomID, req, s.slowBrain, cb)
	rm.StartLoop()

	s.mu.Lock()
	s.rooms[roomID] = rm
	s.mu.Unlock()
	return rm
}

func (s *BattleServer) handleQuickMatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
		return
	}
	var req protocol.QuickMatchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.QuickMatchResponse{OK: false, Error: "invalid_json"})
		return
	}
	s.mu.Lock()
	var matched *game.Room
	for _, rm := range s.rooms {
		if rm.CanQuickJoin(req.TemplateCode) {
			matched = rm
			break
		}
	}
	s.mu.Unlock()

	if matched != nil {
		sum := matched.Summary()
		writeJSON(w, http.StatusOK, protocol.QuickMatchResponse{
			OK:           true,
			RoomID:       sum.RoomID,
			JoinedOpen:   true,
			PlayerCount:  sum.PlayerCount,
			MaxPlayers:   sum.MaxPlayers,
			TemplateCode: sum.TemplateCode,
		})
		return
	}

	tpl := req.Template
	if tpl.Code == "" && req.TemplateCode != "" {
		tpl.Code = req.TemplateCode
	}
	rm := s.createRoomLocked(protocol.CreateRoomRequest{
		HostAccountID: req.AccountID,
		MaxPlayers:    req.MaxPlayers,
		ThemeID:       req.ThemeID,
		Template:      tpl,
	})
	sum := rm.Summary()
	writeJSON(w, http.StatusCreated, protocol.QuickMatchResponse{
		OK:           true,
		RoomID:       sum.RoomID,
		JoinedOpen:   false,
		PlayerCount:  sum.PlayerCount,
		MaxPlayers:   sum.MaxPlayers,
		TemplateCode: sum.TemplateCode,
	})
}

func (s *BattleServer) handleRoomByID(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/battle/rooms/")
	if strings.HasSuffix(rest, "/suspend") {
		roomID := strings.TrimSuffix(rest, "/suspend")
		accID := strings.TrimSpace(r.URL.Query().Get("account_id"))
		s.mu.Lock()
		rm, ok := s.rooms[roomID]
		s.mu.Unlock()
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "room_not_found"})
			return
		}
		snap, err := rm.ExportSoloSuspendSnapshot(accID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "suspend": snap})
		return
	}
	roomID := rest
	s.mu.Lock()
	rm, ok := s.rooms[roomID]
	s.mu.Unlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "room_not_found"})
		return
	}
	writeJSON(w, http.StatusOK, rm.Snapshot())
}

func (s *BattleServer) handleVerifyTicket(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
		return
	}
	var body struct {
		Ticket string `json:"ticket"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_json"})
		return
	}
	p, err := protocol.VerifyTicket(body.Ticket, s.cfg.TicketSecret, time.Now())
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "payload": p})
}

func (s *BattleServer) handleWS(w http.ResponseWriter, r *http.Request) {
	roomID := r.URL.Query().Get("room_id")
	ticketRaw := r.URL.Query().Get("ticket")
	ticket, err := protocol.VerifyTicket(ticketRaw, s.cfg.TicketSecret, time.Now())
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if ticket.RoomID != "" && ticket.RoomID != roomID {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "ticket_room_mismatch"})
		return
	}
	if !s.accLimiter.Allow(ticket.AccountID) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "error": "account_rate_limited"})
		return
	}

	ip := clientIP(r)
	s.mu.Lock()
	rm, ok := s.rooms[roomID]
	if !ok {
		s.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "room_not_found"})
		return
	}
	if s.ipConnCount[ip] >= s.cfg.MaxWSConnsPerIP {
		s.mu.Unlock()
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "error": "ip_ws_conn_limit"})
		return
	}
	s.ipConnCount[ip]++
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		s.ipConnCount[ip]--
		if s.ipConnCount[ip] <= 0 {
			delete(s.ipConnCount, ip)
		}
		s.mu.Unlock()
	}()

	conn, err := ws.Upgrade(w, r, s.cfg.MaxWSMessageBytes)
	if err != nil {
		return
	}
	defer conn.Close()

	if _, err := rm.JoinOrReconnect(ticket, conn); err != nil {
		_ = conn.WriteText([]byte(fmt.Sprintf(`{"type":"error","error":"%s"}`, err.Error())))
		return
	}
	defer rm.Disconnect(ticket.AccountID, conn)

	// Send immediate initial snapshot upon join/reconnect
	if snapBytes, err := json.Marshal(rm.Snapshot()); err == nil {
		_ = conn.WriteText(snapBytes)
	}

	for {
		msg, err := conn.ReadText(90 * time.Second)
		if err != nil {
			return
		}
		var in protocol.ClientInput
		if err := json.Unmarshal(msg, &in); err != nil {
			continue
		}
		if in.Type == "ping" {
			_ = conn.WriteText([]byte(fmt.Sprintf(`{"type":"pong","seq":%d}`, in.Seq)))
			continue
		}
		rm.ApplyInput(ticket.AccountID, in)
	}
}

func clientIP(r *http.Request) string {
	if realIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); realIP != "" {
		return realIP
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
