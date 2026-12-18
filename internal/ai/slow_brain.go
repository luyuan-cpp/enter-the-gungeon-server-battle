package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type HotReloadCfg struct {
	WatchMtimeSeconds        int    `json:"watch_mtime_seconds"`
	OptionalRemoteManifestEv string `json:"optional_remote_manifest_env"`
	EnforceFreeOnly          bool   `json:"enforce_free_only"`
	StripThinkTags           bool   `json:"strip_think_tags"`
	StripMarkdownFence       bool   `json:"strip_markdown_fences"`
}

type MacroCfg struct {
	TTLSeconds         int      `json:"ttl_seconds"`
	RequestTimeoutMS   int      `json:"request_timeout_ms"`
	CooldownOn429Sec   int      `json:"cooldown_on_429_seconds"`
	FallbackMode       string   `json:"fallback_mode"`
	StaleStateGuards   []string `json:"stale_state_guards"`
}

type ProviderEntry struct {
	ID                     string   `json:"id"`
	Priority               int      `json:"priority"`
	BaseURL                string   `json:"base_url"`
	APIKeyEnv              string   `json:"api_key_env"`
	Model                  string   `json:"model"`
	ModelsEndpoint         string   `json:"models_endpoint"`
	FreeModelAllowlistExpr string   `json:"free_model_allowlist_regex"`
	RequireSuffix          string   `json:"require_suffix"`
	PreferredOrder         []string `json:"preferred_order"`
}

type ProvidersConfig struct {
	SchemaVersion  int             `json:"schema_version"`
	HotReload      HotReloadCfg    `json:"hot_reload"`
	MacroDirective MacroCfg        `json:"macro_directive"`
	Providers      []ProviderEntry `json:"providers"`
}

type MacroPlan struct {
	Directive     string    `json:"directive"` // "FLANK_PRESSURE" | "HUNT_RESCUER" | "ALL_IN_BURST" | "COVER_REGROUP"
	FocusTargetID string    `json:"focus_target_id"`
	Callout       string    `json:"callout"`
	Source        string    `json:"source"` // provider id or "local_heuristic_strategist"
	IssuedAt      time.Time `json:"issued_at"`
	TTLSeconds    int       `json:"ttl_seconds"`
}

type LiveBattleSnapshot struct {
	Wave             int
	Players          []PlayerSnapshot
	ActiveRescue     bool
	AliveEnemyCount  int
	FeverActive      bool
}

var (
	thinkTagRe = regexp.MustCompile(`(?s)<think>.*?</think>`)
	fenceRe    = regexp.MustCompile("(?s)```(?:json)?\\s*(.*?)\\s*```")
)

type SlowBrain struct {
	mu              sync.Mutex
	configPath      string
	lastModTime     time.Time
	lastCheckAt     time.Time
	cfg             ProvidersConfig
	cooldowns       map[string]time.Time
	resolvedMod     map[string]string
	resolvedAt      map[string]time.Time
	modelCacheTTL   time.Duration
	httpClient      *http.Client
	nowFn           func() time.Time
}

func NewSlowBrain(configPath string) *SlowBrain {
	sb := &SlowBrain{
		configPath:    configPath,
		cooldowns:     make(map[string]time.Time),
		resolvedMod:   make(map[string]string),
		resolvedAt:    make(map[string]time.Time),
		modelCacheTTL: 30 * time.Minute,
		httpClient:    &http.Client{Timeout: 4500 * time.Millisecond},
		nowFn:         time.Now,
	}
	_ = sb.ReloadIfChanged(true)
	return sb
}

func (sb *SlowBrain) ReloadIfChanged(force bool) error {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	if sb.configPath == "" {
		return nil
	}
	now := sb.nowFn()
	interval := time.Duration(sb.cfg.HotReload.WatchMtimeSeconds) * time.Second
	if interval <= 0 {
		interval = 15 * time.Second
	}
	if !force && now.Sub(sb.lastCheckAt) < interval {
		return nil
	}
	sb.lastCheckAt = now
	if remoteEnv := sb.cfg.HotReload.OptionalRemoteManifestEv; remoteEnv != "" {
		if remoteURL := strings.TrimSpace(os.Getenv(remoteEnv)); remoteURL != "" {
			if err := sb.reloadFromRemoteLocked(remoteURL); err == nil {
				return nil
			}
		}
	}
	st, err := os.Stat(sb.configPath)
	if err != nil {
		return err
	}
	if !force && !st.ModTime().After(sb.lastModTime) {
		return nil
	}
	raw, err := os.ReadFile(sb.configPath)
	if err != nil {
		return err
	}
	var parsed ProvidersConfig
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return err
	}
	sort.Slice(parsed.Providers, func(i, j int) bool {
		return parsed.Providers[i].Priority < parsed.Providers[j].Priority
	})
	sb.cfg = parsed
	sb.lastModTime = st.ModTime()
	// Clear cached /v1/models resolutions so newly configured free models activate immediately.
	sb.resolvedMod = make(map[string]string)
	sb.resolvedAt = make(map[string]time.Time)
	if parsed.MacroDirective.RequestTimeoutMS > 0 {
		sb.httpClient.Timeout = time.Duration(parsed.MacroDirective.RequestTimeoutMS) * time.Millisecond
	}
	return nil
}

func (sb *SlowBrain) reloadFromRemoteLocked(remoteURL string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, remoteURL, nil)
	if err != nil {
		return err
	}
	resp, err := sb.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("remote manifest status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return err
	}
	var parsed ProvidersConfig
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Providers) == 0 {
		return errors.New("invalid remote manifest")
	}
	parsed.HotReload.EnforceFreeOnly = true // Never let remote manifest relax free-only guard
	sort.Slice(parsed.Providers, func(i, j int) bool {
		return parsed.Providers[i].Priority < parsed.Providers[j].Priority
	})
	sb.cfg = parsed
	sb.resolvedMod = make(map[string]string)
	sb.resolvedAt = make(map[string]time.Time)
	return nil
}

// MarkProvider429 places a provider into cooldown so traffic automatically fails over.
func (sb *SlowBrain) MarkProvider429(providerID string) {
	sb.mu.Lock()
	defer sb.mu.Unlock()
	cd := sb.cfg.MacroDirective.CooldownOn429Sec
	if cd <= 0 {
		cd = 120
	}
	sb.cooldowns[providerID] = sb.nowFn().Add(time.Duration(cd) * time.Second)
}

func (sb *SlowBrain) IsProviderCoolingDown(providerID string) bool {
	sb.mu.Lock()
	defer sb.mu.Unlock()
	until, ok := sb.cooldowns[providerID]
	return ok && sb.nowFn().Before(until)
}

// RequestMacroPlan queries free LLM providers in priority order; falls back with 0 latency to local heuristic strategist.
func (sb *SlowBrain) RequestMacroPlan(ctx context.Context, snap LiveBattleSnapshot, enableLLM bool) MacroPlan {
	_ = sb.ReloadIfChanged(false)

	sb.mu.Lock()
	cfg := sb.cfg
	sb.mu.Unlock()

	ttl := cfg.MacroDirective.TTLSeconds
	if ttl <= 0 {
		ttl = 18
	}

	if enableLLM {
		for _, p := range cfg.Providers {
			if sb.IsProviderCoolingDown(p.ID) {
				continue
			}
			apiKey := ""
			if p.APIKeyEnv != "" {
				apiKey = strings.TrimSpace(os.Getenv(p.APIKeyEnv))
				if apiKey == "" {
					continue // Unconfigured key: skip immediately with 0 network wait.
				}
			} else if p.ID == "ollama-local" && os.Getenv("ENABLE_OLLAMA_LOCAL") != "true" {
				continue // Avoid blocking on offline local ollama unless explicitly opted in.
			}
			plan, statusCode, err := sb.callProvider(ctx, p, apiKey, snap, ttl)
			if err == nil {
				return plan
			}
			if statusCode == http.StatusTooManyRequests {
				sb.MarkProvider429(p.ID)
			}
		}
	}

	return LocalHeuristicStrategist(snap, sb.nowFn(), ttl)
}

func (sb *SlowBrain) callProvider(ctx context.Context, p ProviderEntry, apiKey string, snap LiveBattleSnapshot, ttl int) (MacroPlan, int, error) {
	modelName := p.Model
	if modelName == "" || modelName == "auto" {
		resolved, code, err := sb.resolveAutoModel(ctx, p, apiKey)
		if err != nil {
			return MacroPlan{}, code, err
		}
		modelName = resolved
	}
	if sb.cfg.HotReload.EnforceFreeOnly && !isModelAllowedFree(p, modelName) {
		return MacroPlan{}, 0, errors.New("model rejected by free-only policy")
	}

	prompt := fmt.Sprintf(
		`Return strict JSON {"directive":"FLANK_PRESSURE|HUNT_RESCUER|ALL_IN_BURST|COVER_REGROUP","focus_target_id":"...","callout":"short Chinese tactical bark"} for Wave %d, active_rescue=%v, fever=%v, alive_enemies=%d.`,
		snap.Wave, snap.ActiveRescue, snap.FeverActive, snap.AliveEnemyCount,
	)
	reqBody, _ := json.Marshal(map[string]any{
		"model": modelName,
		"messages": []map[string]string{
			{"role": "system", "content": "You are a concise Daoist dungeon boss tactician. Output valid JSON only."},
			{"role": "user", "content": prompt},
		},
		"temperature": 0.4,
		"max_tokens":  120,
	})
	url := strings.TrimRight(p.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(reqBody))
	if err != nil {
		return MacroPlan{}, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := sb.httpClient.Do(req)
	if err != nil {
		return MacroPlan{}, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return MacroPlan{}, resp.StatusCode, fmt.Errorf("provider %s status %d", p.ID, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32768))
	if err != nil {
		return MacroPlan{}, resp.StatusCode, err
	}
	var chatResp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &chatResp); err != nil || len(chatResp.Choices) == 0 {
		return MacroPlan{}, resp.StatusCode, errors.New("empty chat completion")
	}
	plan, err := ParseSanitizedMacroJSON(chatResp.Choices[0].Message.Content)
	if err != nil {
		return MacroPlan{}, resp.StatusCode, err
	}
	plan.Source = p.ID + ":" + modelName
	plan.IssuedAt = sb.nowFn()
	plan.TTLSeconds = ttl
	return plan, http.StatusOK, nil
}

func (sb *SlowBrain) resolveAutoModel(ctx context.Context, p ProviderEntry, apiKey string) (string, int, error) {
	now := sb.nowFn()
	sb.mu.Lock()
	if cached, ok := sb.resolvedMod[p.ID]; ok && cached != "" {
		if ts, okTS := sb.resolvedAt[p.ID]; okTS && now.Sub(ts) < sb.modelCacheTTL {
			sb.mu.Unlock()
			return cached, http.StatusOK, nil
		}
	}
	sb.mu.Unlock()

	ep := p.ModelsEndpoint
	if ep == "" {
		ep = "/models"
	}
	url := strings.TrimRight(p.BaseURL, "/") + ep
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", 0, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := sb.httpClient.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", resp.StatusCode, fmt.Errorf("models endpoint status %d", resp.StatusCode)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&list); err != nil {
		return "", resp.StatusCode, err
	}
	var allowed []string
	for _, m := range list.Data {
		if isModelAllowedFree(p, m.ID) {
			allowed = append(allowed, m.ID)
		}
	}
	chosen := pickPreferredModel(allowed, p.PreferredOrder)
	if chosen == "" {
		return "", resp.StatusCode, errors.New("no allowed free model discovered")
	}
	sb.mu.Lock()
	sb.resolvedMod[p.ID] = chosen
	sb.resolvedAt[p.ID] = sb.nowFn()
	sb.mu.Unlock()
	return chosen, http.StatusOK, nil
}

func isModelAllowedFree(p ProviderEntry, modelID string) bool {
	if p.RequireSuffix != "" && !strings.HasSuffix(modelID, p.RequireSuffix) {
		return false
	}
	if p.FreeModelAllowlistExpr != "" {
		re, err := regexp.Compile("(?i)" + p.FreeModelAllowlistExpr)
		if err != nil || !re.MatchString(modelID) {
			return false
		}
	}
	return true
}

func pickPreferredModel(allowed, preferred []string) string {
	for _, pref := range preferred {
		lp := strings.ToLower(pref)
		for _, cand := range allowed {
			if strings.Contains(strings.ToLower(cand), lp) {
				return cand
			}
		}
	}
	if len(allowed) > 0 {
		return allowed[0]
	}
	return ""
}

func ParseSanitizedMacroJSON(raw string) (MacroPlan, error) {
	s := thinkTagRe.ReplaceAllString(raw, "")
	if m := fenceRe.FindStringSubmatch(s); len(m) == 2 {
		s = m[1]
	}
	s = strings.TrimSpace(s)
	var plan MacroPlan
	if err := json.Unmarshal([]byte(s), &plan); err != nil {
		return MacroPlan{}, err
	}
	switch plan.Directive {
	case "FLANK_PRESSURE", "HUNT_RESCUER", "ALL_IN_BURST", "COVER_REGROUP":
	default:
		plan.Directive = "FLANK_PRESSURE"
	}
	return plan, nil
}

// LocalHeuristicStrategist provides 0-latency offline/rate-limited macro directives.
func LocalHeuristicStrategist(snap LiveBattleSnapshot, now time.Time, ttl int) MacroPlan {
	if ttl <= 0 {
		ttl = 18
	}
	if snap.ActiveRescue {
		rescuerID := ""
		for _, p := range snap.Players {
			if p.RescuingID != "" && !p.Downed {
				rescuerID = p.ID
				break
			}
		}
		return MacroPlan{
			Directive:     "HUNT_RESCUER",
			FocusTargetID: rescuerID,
			Callout:       "休想救人！火符封路！",
			Source:        "local_heuristic_strategist",
			IssuedAt:      now,
			TTLSeconds:    ttl,
		}
	}
	var lowest *PlayerSnapshot
	for i := range snap.Players {
		p := &snap.Players[i]
		if p.Downed || p.MaxHP <= 0 {
			continue
		}
		if lowest == nil || (p.HP/p.MaxHP) < (lowest.HP/lowest.MaxHP) {
			lowest = p
		}
	}
	if lowest != nil && lowest.HP/lowest.MaxHP < 0.45 {
		return MacroPlan{
			Directive:     "ALL_IN_BURST",
			FocusTargetID: lowest.ID,
			Callout:       "破绽已露，齐射压阵！",
			Source:        "local_heuristic_strategist",
			IssuedAt:      now,
			TTLSeconds:    ttl,
		}
	}
	if snap.FeverActive {
		return MacroPlan{
			Directive:  "COVER_REGROUP",
			Callout:    "避其连斩锋芒，借柱周旋！",
			Source:     "local_heuristic_strategist",
			IssuedAt:   now,
			TTLSeconds: ttl,
		}
	}
	focus := ""
	if lowest != nil {
		focus = lowest.ID
	}
	return MacroPlan{
		Directive:     "FLANK_PRESSURE",
		FocusTargetID: focus,
		Callout:       "弧线合围，守好灯廊！",
		Source:        "local_heuristic_strategist",
		IssuedAt:      now,
		TTLSeconds:    ttl,
	}
}

// ValidateAndInterceptMacro enforces the stale-state / battle-shift guards before applying any slow-brain plan.
func ValidateAndInterceptMacro(plan MacroPlan, live LiveBattleSnapshot, now time.Time) (MacroPlan, bool, string) {
	ttl := plan.TTLSeconds
	if ttl <= 0 {
		ttl = 18
	}
	// Guard 1: drop_if_ttl_expired
	if !plan.IssuedAt.IsZero() && now.Sub(plan.IssuedAt) > time.Duration(ttl)*time.Second {
		return MacroPlan{}, false, "drop_if_ttl_expired"
	}
	// Guard 2: cancel_hunt_rescuer_if_no_active_rescue
	if plan.Directive == "HUNT_RESCUER" && !live.ActiveRescue {
		return MacroPlan{}, false, "cancel_hunt_rescuer_if_no_active_rescue"
	}
	// Guard 3 & 4: check focus target against live snapshot
	if plan.FocusTargetID != "" {
		var focus *PlayerSnapshot
		for i := range live.Players {
			if live.Players[i].ID == plan.FocusTargetID {
				focus = &live.Players[i]
				break
			}
		}
		if focus == nil || focus.Downed || focus.HP <= 0 {
			// retarget_alive_player_if_focus_downed
			retargeted := ""
			for _, p := range live.Players {
				if !p.Downed && p.HP > 0 {
					retargeted = p.ID
					break
				}
			}
			if retargeted == "" {
				return MacroPlan{}, false, "no_alive_target"
			}
			plan.FocusTargetID = retargeted
			return plan, true, "retarget_alive_player_if_focus_downed"
		}
		// cancel_all_in_burst_if_target_healed_above_threshold
		if plan.Directive == "ALL_IN_BURST" && focus.MaxHP > 0 && (focus.HP/focus.MaxHP) > 0.65 {
			return MacroPlan{}, false, "cancel_all_in_burst_if_target_healed_above_threshold"
		}
	}
	return plan, true, "accepted"
}
