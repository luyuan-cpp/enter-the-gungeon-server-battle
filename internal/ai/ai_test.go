package ai

import (
	"context"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFastBrainAimJitterWithin7Degrees(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	b := EnemyBrainState{}
	p := PlayerSnapshot{ID: "p1", X: 8, Y: 0, HP: 100, MaxHP: 100}
	fired := 0
	for i := 0; i < 60; i++ {
		b.FireCooldown = 0
		dec := StepFastBrain(&b, FastBrainInput{
			EnemyX: 0, EnemyY: 0, BaseSpeed: 3.5, Players: []PlayerSnapshot{p}, DT: 0.05,
		}, rng)
		if dec.ShouldFire {
			fired++
			deg := math.Abs(dec.AimAngle * 180.0 / math.Pi)
			if deg > AimLeadJitterMaxDeg+0.01 {
				t.Fatalf("aim jitter exceeded ±7°: got %.3f°", deg)
			}
		}
	}
	if fired == 0 {
		t.Fatal("expected enemy to fire at least once")
	}
}

func TestFastBrainPunishPostRollAndDisruptRescue(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	b := EnemyBrainState{}
	// Player 1 just exited roll i-frames -> PUNISH_POST_ROLL
	dec := StepFastBrain(&b, FastBrainInput{
		EnemyX: 0, EnemyY: 0, BaseSpeed: 3.5, DT: 0.05,
		Players: []PlayerSnapshot{
			{ID: "p1", X: 5, Y: 0, HP: 100, MaxHP: 100, PostRollVulnerableLeft: 0.4},
			{ID: "p2", X: 3, Y: 0, HP: 100, MaxHP: 100},
		},
	}, rng)
	if dec.State != "PUNISH_POST_ROLL" || dec.FocusID != "p1" {
		t.Fatalf("expected PUNISH_POST_ROLL on p1, got state=%s focus=%s", dec.State, dec.FocusID)
	}

	// Player 2 starts rescuing downed ally -> DISRUPT_RESCUE overrides
	dec = StepFastBrain(&b, FastBrainInput{
		EnemyX: 0, EnemyY: 0, BaseSpeed: 3.5, DT: 0.05,
		Players: []PlayerSnapshot{
			{ID: "p1", X: 5, Y: 0, HP: 100, MaxHP: 100},
			{ID: "p2", X: 6, Y: 0, HP: 100, MaxHP: 100, RescuingID: "p3"},
		},
	}, rng)
	if dec.State != "DISRUPT_RESCUE" || dec.FocusID != "p2" {
		t.Fatalf("expected DISRUPT_RESCUE on p2, got state=%s focus=%s", dec.State, dec.FocusID)
	}
}

func TestFastBrainHazard04sDelayAndFeint12sExposed(t *testing.T) {
	rng := rand.New(rand.NewSource(99))
	b := EnemyBrainState{}
	in := FastBrainInput{
		EnemyX: 0, EnemyY: 0, BaseSpeed: 4.0, DT: 0.1,
		Players: []PlayerSnapshot{{ID: "p1", X: 6, Y: 0, HP: 100, MaxHP: 100}},
		Hazards: []HazardSnapshot{{X: 0, Y: 0, Radius: 2.0}},
	}
	// First 0.3s (< 0.4s): should NOT evade yet
	for i := 0; i < 3; i++ {
		dec := StepFastBrain(&b, in, rng)
		if dec.State == "EVADE_HAZARD" {
			t.Fatalf("evaded too early at tick %d (reaction delay is 0.4s)", i)
		}
	}
	// At 0.4s: must evade
	dec := StepFastBrain(&b, in, rng)
	if dec.State != "EVADE_HAZARD" {
		t.Fatalf("expected EVADE_HAZARD at 0.4s, got %s", dec.State)
	}

	// Feint dash transitions into 1.2s EXPOSED_VULNERABLE
	b2 := EnemyBrainState{FeintDashLeft: 0.05, FocusTargetID: "p1"}
	dec2 := StepFastBrain(&b2, FastBrainInput{
		EnemyX: 0, EnemyY: 0, BaseSpeed: 4.0, DT: 0.05,
		Players: []PlayerSnapshot{{ID: "p1", X: 5, Y: 0, HP: 100, MaxHP: 100}},
	}, rng)
	if !dec2.Exposed || dec2.State != "EXPOSED_VULNERABLE" {
		t.Fatalf("expected EXPOSED_VULNERABLE after feint dash, got %+v", dec2)
	}
	if math.Abs(b2.ExposedLeft-FeintExposedDurSec) > 0.001 {
		t.Fatalf("expected 1.2s exposed duration, got %.2f", b2.ExposedLeft)
	}
}

func TestSlowBrain429FailoverHotReloadAndStaleGuards(t *testing.T) {
	// Mock provider 1 returns 429; provider 2 serves /models + /chat/completions with <think> & fences
	srv429 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv429.Close()

	srvOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"qwen-free:free"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"<think>thinking...</think>\n` + "```json\\n{\\\"directive\\\":\\\"ALL_IN_BURST\\\",\\\"focus_target_id\\\":\\\"p1\\\",\\\"callout\\\":\\\"火符齐发\\\"}\\n```" + `"}}]}`))
	}))
	defer srvOK.Close()

	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "providers.json")
	cfgJSON := `{
		"schema_version": 1,
		"hot_reload": {"watch_mtime_seconds": 1, "enforce_free_only": true, "strip_think_tags": true, "strip_markdown_fences": true},
		"macro_directive": {"ttl_seconds": 18, "request_timeout_ms": 2000, "cooldown_on_429_seconds": 120},
		"providers": [
			{"id": "p_429", "priority": 1, "base_url": "` + srv429.URL + `", "api_key_env": "TEST_LLM_KEY", "model": "auto", "models_endpoint": "/models", "free_model_allowlist_regex": ".*"},
			{"id": "p_ok", "priority": 2, "base_url": "` + srvOK.URL + `", "api_key_env": "TEST_LLM_KEY", "model": "auto", "models_endpoint": "/models", "require_suffix": ":free", "preferred_order": ["qwen"]}
		]
	}`
	if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_LLM_KEY", "dummy-local-test")

	sb := NewSlowBrain(cfgPath)
	snap := LiveBattleSnapshot{
		Wave: 2,
		Players: []PlayerSnapshot{
			{ID: "p1", HP: 40, MaxHP: 120},
			{ID: "p2", HP: 100, MaxHP: 120},
		},
		AliveEnemyCount: 3,
	}
	plan := sb.RequestMacroPlan(context.Background(), snap, true)
	if !sb.IsProviderCoolingDown("p_429") {
		t.Fatal("expected p_429 to enter 429 cooldown")
	}
	if plan.Source != "p_ok:qwen-free:free" || plan.Directive != "ALL_IN_BURST" {
		t.Fatalf("unexpected failover plan: %+v", plan)
	}

	// Stale guards:
	now := time.Now()
	// 1) TTL expired
	if _, ok, reason := ValidateAndInterceptMacro(MacroPlan{Directive: "FLANK_PRESSURE", IssuedAt: now.Add(-25 * time.Second), TTLSeconds: 18}, snap, now); ok || reason != "drop_if_ttl_expired" {
		t.Fatalf("expected drop_if_ttl_expired, got ok=%v reason=%s", ok, reason)
	}
	// 2) Cancel HUNT_RESCUER when no active rescue
	if _, ok, reason := ValidateAndInterceptMacro(MacroPlan{Directive: "HUNT_RESCUER", IssuedAt: now, TTLSeconds: 18}, snap, now); ok || reason != "cancel_hunt_rescuer_if_no_active_rescue" {
		t.Fatalf("expected cancel_hunt_rescuer_if_no_active_rescue, got ok=%v reason=%s", ok, reason)
	}
	// 3) Cancel ALL_IN_BURST if target healed above 65%
	healedSnap := LiveBattleSnapshot{Players: []PlayerSnapshot{{ID: "p1", HP: 95, MaxHP: 120}}}
	if _, ok, reason := ValidateAndInterceptMacro(MacroPlan{Directive: "ALL_IN_BURST", FocusTargetID: "p1", IssuedAt: now, TTLSeconds: 18}, healedSnap, now); ok || reason != "cancel_all_in_burst_if_target_healed_above_threshold" {
		t.Fatalf("expected cancel_all_in_burst_if_target_healed_above_threshold, got ok=%v reason=%s", ok, reason)
	}
	// 4) Retarget alive player if focus downed
	downedSnap := LiveBattleSnapshot{Players: []PlayerSnapshot{{ID: "p1", HP: 0, MaxHP: 120, Downed: true}, {ID: "p2", HP: 90, MaxHP: 120}}}
	retargeted, ok, reason := ValidateAndInterceptMacro(MacroPlan{Directive: "FLANK_PRESSURE", FocusTargetID: "p1", IssuedAt: now, TTLSeconds: 18}, downedSnap, now)
	if !ok || retargeted.FocusTargetID != "p2" || reason != "retarget_alive_player_if_focus_downed" {
		t.Fatalf("expected retarget to p2, got ok=%v plan=%+v reason=%s", ok, retargeted, reason)
	}
}

func TestSlowBrainAutoModelTTLUpgradeAndRemoteManifest(t *testing.T) {
	// Simulate /models returning v1 first, then a stronger free v2 after cache TTL expires
	callCount := 0
	mockProvider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			callCount++
			if callCount == 1 {
				_, _ = w.Write([]byte(`{"data":[{"id":"qwen-v1:free"}]}`))
			} else {
				_, _ = w.Write([]byte(`{"data":[{"id":"deepseek-r2:free"},{"id":"qwen-v1:free"}]}`))
			}
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"directive\":\"FLANK_PRESSURE\",\"focus_target_id\":\"p1\",\"callout\":\"新军师登场\"}"}}]}`))
	}))
	defer mockProvider.Close()

	remoteManifest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"schema_version": 1,
			"hot_reload": {"watch_mtime_seconds": 1, "optional_remote_manifest_env": "TEST_REMOTE_MANIFEST", "enforce_free_only": true},
			"macro_directive": {"ttl_seconds": 18, "request_timeout_ms": 2000, "cooldown_on_429_seconds": 120},
			"providers": [
				{"id": "remote_free", "priority": 1, "base_url": "` + mockProvider.URL + `", "api_key_env": "TEST_LLM_KEY2", "model": "auto", "models_endpoint": "/models", "require_suffix": ":free", "preferred_order": ["deepseek", "qwen"]}
			]
		}`))
	}))
	defer remoteManifest.Close()

	tmpCfg := filepath.Join(t.TempDir(), "base.json")
	_ = os.WriteFile(tmpCfg, []byte(`{"schema_version":1,"hot_reload":{"watch_mtime_seconds":1,"optional_remote_manifest_env":"TEST_REMOTE_MANIFEST","enforce_free_only":true},"providers":[]}`), 0644)
	t.Setenv("TEST_LLM_KEY2", "dummy-key")
	t.Setenv("TEST_REMOTE_MANIFEST", remoteManifest.URL)

	curTime := time.Now()
	sb := NewSlowBrain(tmpCfg)
	sb.nowFn = func() time.Time { return curTime }
	sb.modelCacheTTL = 5 * time.Minute
	_ = sb.ReloadIfChanged(true)

	snap := LiveBattleSnapshot{Wave: 1, Players: []PlayerSnapshot{{ID: "p1", HP: 100, MaxHP: 100}}}
	p1 := sb.RequestMacroPlan(context.Background(), snap, true)
	if p1.Source != "remote_free:qwen-v1:free" {
		t.Fatalf("expected initial v1 free model, got %s", p1.Source)
	}
	// Advance clock past TTL -> auto-discovery upgrades to stronger deepseek-r2:free with zero restart!
	curTime = curTime.Add(10 * time.Minute)
	p2 := sb.RequestMacroPlan(context.Background(), snap, true)
	if p2.Source != "remote_free:deepseek-r2:free" {
		t.Fatalf("expected auto-upgraded deepseek-r2:free after TTL, got %s", p2.Source)
	}
}
