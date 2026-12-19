package protocol

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// All structs use flat arrays/primitives so Unity JsonUtility can deserialize them directly.

type TicketPayload struct {
	AccountID string `json:"account_id"`
	Nickname  string `json:"nickname"`
	RoomID    string `json:"room_id"`
	Role      string `json:"role"` // "host" | "member"
	HeroID    string `json:"hero_id"`
	SkinID    string `json:"skin_id"`
	PetID     string `json:"pet_id"`
	ExpiresAt int64  `json:"expires_at"`
}

func SignTicket(p TicketPayload, secret string) (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return body + "." + sig, nil
}

func VerifyTicket(token, secret string, now time.Time) (TicketPayload, error) {
	var p TicketPayload
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return p, errors.New("malformed ticket")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0]))
	expected := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(parts[1]), []byte(expected)) {
		return p, errors.New("invalid ticket signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return p, errors.New("invalid ticket encoding")
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, errors.New("invalid ticket payload")
	}
	if p.AccountID == "" || p.ExpiresAt < now.Unix() {
		return p, errors.New("ticket expired or missing account_id")
	}
	return p, nil
}

type PveTemplateConfig struct {
	Code            string  `json:"code"`
	Name            string  `json:"name"`
	Personality     string  `json:"personality"`      // "aggressive" | "tactical" | "trickster" | "balanced"
	EnemyHPScale    float64 `json:"enemy_hp_scale"`   // [0.6, 2.5]
	EnemySpeedScale float64 `json:"enemy_speed_scale"`// [0.7, 1.6]
	SpawnRateScale  float64 `json:"spawn_rate_scale"` // [0.6, 2.0]
	FeintFrequency  float64 `json:"feint_frequency"`  // [0.0, 1.0]
	EnableLLM       bool    `json:"enable_llm"`
	EnableEasterEgg bool    `json:"enable_easter_egg"`
	RewardCapRatio  float64 `json:"reward_cap_ratio"` // Anti-farm cap computed server-side
}

func DefaultTemplate() PveTemplateConfig {
	return PveTemplateConfig{
		Code:            "STD001",
		Name:            "新春镇宫标准试炼",
		Personality:     "balanced",
		EnemyHPScale:    1.0,
		EnemySpeedScale: 1.0,
		SpawnRateScale:  1.0,
		FeintFrequency:  0.35,
		EnableLLM:       true,
		EnableEasterEgg: true,
		RewardCapRatio:  1.0,
	}
}

func ClampTemplate(cfg PveTemplateConfig) PveTemplateConfig {
	if cfg.Name == "" {
		cfg.Name = "自定义灵铳地宫"
	}
	switch cfg.Personality {
	case "aggressive", "tactical", "trickster", "balanced":
	default:
		cfg.Personality = "balanced"
	}
	cfg.EnemyHPScale = clamp(cfg.EnemyHPScale, 0.6, 2.5, 1.0)
	cfg.EnemySpeedScale = clamp(cfg.EnemySpeedScale, 0.7, 1.6, 1.0)
	cfg.SpawnRateScale = clamp(cfg.SpawnRateScale, 0.6, 2.0, 1.0)
	cfg.FeintFrequency = clamp(cfg.FeintFrequency, 0.0, 1.0, 0.35)
	// Prevent farm exploits via ultra-easy custom sliders: scale reward ratio conservatively.
	difficulty := (cfg.EnemyHPScale + cfg.EnemySpeedScale + cfg.SpawnRateScale) / 3.0
	if difficulty < 1.0 {
		cfg.RewardCapRatio = difficulty
	} else {
		cfg.RewardCapRatio = 1.0
	}
	return cfg
}

func clamp(v, lo, hi, fallback float64) float64 {
	if v == 0 {
		return fallback
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

type CreateRoomRequest struct {
	HostAccountID string            `json:"host_account_id"`
	MaxPlayers    int               `json:"max_players"`
	ThemeID       string            `json:"theme_id"`
	SharedDLCID   string            `json:"shared_dlc_id"`
	Template      PveTemplateConfig `json:"template"`
}

type CreateRoomResponse struct {
	OK           bool              `json:"ok"`
	RoomID       string            `json:"room_id"`
	MaxPlayers   int               `json:"max_players"`
	ThemeID      string            `json:"theme_id"`
	SharedDLCID  string            `json:"shared_dlc_id"`
	TemplateCode string            `json:"template_code"`
	Template     PveTemplateConfig `json:"template"`
	Error        string            `json:"error"`
}

type ClientInput struct {
	Type        string  `json:"type"` // "input" | "ping" | "switch_weapon" | "shop_buy" | "shop_reroll" | "shop_seal" | "shop_skip" | "use_altar" | "use_blank" | "flip_table" | "open_chest" | "select_hero" | "next_room" | "auto_aim"
	Seq         int64   `json:"seq"`
	MoveX       float64 `json:"move_x"`
	MoveY       float64 `json:"move_y"`
	AimX        float64 `json:"aim_x"`
	AimY        float64 `json:"aim_y"`
	Fire        bool    `json:"fire"`
	DodgeRoll   bool    `json:"dodge_roll"`
	Rescue      bool    `json:"rescue"`
	WeaponIndex int     `json:"weapon_index"`
	ShopItemID  string  `json:"shop_item_id"`
	SealRelicID string  `json:"seal_relic_id"`
	HeroID      string  `json:"hero_id"`
	AutoAim     bool    `json:"auto_aim"`
}

type PlayerView struct {
	AccountID         string   `json:"account_id"`
	Nickname          string   `json:"nickname"`
	X                 float64  `json:"x"`
	Y                 float64  `json:"y"`
	FacingX           float64  `json:"facing_x"`
	FacingY           float64  `json:"facing_y"`
	HP                float64  `json:"hp"`
	MaxHP             float64  `json:"max_hp"`
	Shield            float64  `json:"shield"`
	WeaponID          string   `json:"weapon_id"`
	WeaponName        string   `json:"weapon_name"`
	WeaponTier        int      `json:"weapon_tier"`
	Element           string   `json:"element"`
	Rolling           bool     `json:"rolling"`
	Invulnerable      bool     `json:"invulnerable"`
	RollCooldownRatio float64  `json:"roll_cooldown_ratio"`
	Downed            bool     `json:"downed"`
	RescuingID        string   `json:"rescuing_id"`
	RescueProgress    float64  `json:"rescue_progress"`
	Connected         bool     `json:"connected"`
	AutoAim           bool     `json:"auto_aim"`
	HeroID            string   `json:"hero_id"`
	SkinID            string   `json:"skin_id"`
	PetID             string   `json:"pet_id"`
	Blanks            int      `json:"blanks"`
	Keys              int      `json:"keys"`
	ActiveSynergy     string   `json:"active_synergy"`
	ShopDiscount      float64  `json:"shop_discount"`
	Relics            []string `json:"relics"`
	Kills             int      `json:"kills"`
	Coins             int      `json:"coins"`
}

type EnemyView struct {
	ID            string  `json:"id"`
	Archetype     string  `json:"archetype"`
	Name          string  `json:"name"`
	IsBoss        bool    `json:"is_boss"`
	BossPhase     int     `json:"boss_phase"`
	X             float64 `json:"x"`
	Y             float64 `json:"y"`
	HP            float64 `json:"hp"`
	MaxHP         float64 `json:"max_hp"`
	State         string  `json:"state"`
	Exposed       bool    `json:"exposed"`
	ElementMark   string  `json:"element_mark"`
	FocusTargetID string  `json:"focus_target_id"`
}

type BulletView struct {
	ID        string  `json:"id"`
	OwnerType string  `json:"owner_type"` // "player" | "enemy"
	OwnerID   string  `json:"owner_id"`
	Element   string  `json:"element"`
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	VX        float64 `json:"vx"`
	VY        float64 `json:"vy"`
}

type PropView struct {
	ID     string  `json:"id"`
	Kind   string  `json:"kind"` // "pillar" | "firecracker_barrel" | "hazard_zone" | "portal" | "spirit_shop" | "fortune_altar" | "table_up" | "table_flipped" | "chest_closed" | "chest_open" | "pickup_heart" | "pickup_armor" | "pickup_key" | "pickup_blank" | "pickup_upgrade"
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Radius float64 `json:"radius"`
	HP     float64 `json:"hp"`
	MaxHP  float64 `json:"max_hp"`
	Active bool    `json:"active"`
}

type ShopOfferView struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Kind  string `json:"kind"` // "heal" | "upgrade" | "relic"
	Cost  int    `json:"cost"`
	Desc  string `json:"desc"`
	Sold  bool   `json:"sold"`
}

type CombatEventView struct {
	ID    int64   `json:"id"`
	Kind  string  `json:"kind"` // "crit" | "synergy" | "fever" | "barrel" | "boss_phase" | "rescue" | "shop" | "room_clear"
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	Text  string  `json:"text"`
	Value int     `json:"value"`
}

type RoomSnapshot struct {
	Type           string            `json:"type"` // "snapshot"
	RoomID         string            `json:"room_id"`
	RoomName       string            `json:"room_name"`
	FloorBgKey     string            `json:"floor_bg_key"`
	TemplateCode   string            `json:"template_code"`
	Tick           int64             `json:"tick"`
	Wave           int               `json:"wave"`
	MaxWaves       int               `json:"max_waves"`
	Status         string            `json:"status"` // "waiting" | "running" | "victory" | "defeat"
	Phase          string            `json:"phase"`  // "combat" | "intermission" | "boss" | "victory" | "defeat"
	PortalOpen     bool              `json:"portal_open"`
	IntermissionLeft float64         `json:"intermission_left"`
	FeverCombo     int               `json:"fever_combo"`
	FeverActive    bool              `json:"fever_active"`
	SynergyCount   int               `json:"synergy_count"`
	MacroDirective string            `json:"macro_directive"`
	MacroSource    string            `json:"macro_source"`
	MacroCallout   string            `json:"macro_callout"`
	Players        []PlayerView      `json:"players"`
	Enemies        []EnemyView       `json:"enemies"`
	Bullets        []BulletView      `json:"bullets"`
	Props          []PropView        `json:"props"`
	ShopOffers     []ShopOfferView   `json:"shop_offers"`
	Events         []CombatEventView `json:"events"`
}

type RoomSummary struct {
	RoomID       string `json:"room_id"`
	HostID       string `json:"host_id"`
	PlayerCount  int    `json:"player_count"`
	MaxPlayers   int    `json:"max_players"`
	Wave         int    `json:"wave"`
	MaxWaves     int    `json:"max_waves"`
	Status       string `json:"status"`
	TemplateCode string `json:"template_code"`
	ThemeID      string `json:"theme_id"`
}

type RoomListResponse struct {
	OK    bool          `json:"ok"`
	Rooms []RoomSummary `json:"rooms"`
}

type QuickMatchRequest struct {
	AccountID    string            `json:"account_id"`
	MaxPlayers   int               `json:"max_players"`
	ThemeID      string            `json:"theme_id"`
	TemplateCode string            `json:"template_code"`
	Template     PveTemplateConfig `json:"template"`
}

type QuickMatchResponse struct {
	OK           bool   `json:"ok"`
	RoomID       string `json:"room_id"`
	JoinedOpen   bool   `json:"joined_open"`
	PlayerCount  int    `json:"player_count"`
	MaxPlayers   int    `json:"max_players"`
	TemplateCode string `json:"template_code"`
	Error        string `json:"error"`
}

type SettlementPlayer struct {
	AccountID    string `json:"account_id"`
	Kills        int    `json:"kills"`
	Coins        int    `json:"coins"`
	Synergies    int    `json:"synergies"`
	Survived     bool   `json:"survived"`
}

type SettlementReport struct {
	RoomID         string             `json:"room_id"`
	TemplateCode   string             `json:"template_code"`
	Result         string             `json:"result"` // "victory" | "defeat"
	WaveReached    int                `json:"wave_reached"`
	DurationSec    int                `json:"duration_sec"`
	RewardCapRatio float64            `json:"reward_cap_ratio"`
	Players        []SettlementPlayer `json:"players"`
}
