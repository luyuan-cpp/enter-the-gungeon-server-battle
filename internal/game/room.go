package game

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"net/http"
	"sync"
	"time"

	"enter-the-gungeon/server-battle/internal/ai"
	"enter-the-gungeon/server-battle/internal/protocol"
	"enter-the-gungeon/server-battle/internal/ws"
)

const (
	TickRateHz             = 20
	TickDT                 = 1.0 / float64(TickRateHz)
	ArenaHalfW             = 16.0
	ArenaHalfH             = 10.0
	DodgeRollDurSec        = 0.45
	DodgeIFrameDurSec      = 0.32
	DodgeCooldownSec       = 0.95
	PostRollVulnWindowSec  = 0.55
	RescueDurationSec      = 2.50
	RescueRange            = 2.6
	FeverThresholdKills    = 8
	FeverDurationSec       = 10.0
	FeverComboDecaySec     = 5.0
	IntermissionTimeoutSec = 22.0
)

type WeaponSpec struct {
	ID       string
	Name     string
	Element  string // "fire" | "thunder" | "jade" | "metal"
	Damage   float64
	Cooldown float64
	Speed    float64
	Pellets  int
	Spread   float64
}

var WeaponCatalog = []WeaponSpec{
	{ID: "rune_spirit_gun", Name: "符文机关灵铳", Element: "fire", Damage: 26, Cooldown: 0.24, Speed: 16.5, Pellets: 1, Spread: 0.04},
	{ID: "copper_coin_darts", Name: "招财铜钱飞镖", Element: "metal", Damage: 14, Cooldown: 0.29, Speed: 15.0, Pellets: 3, Spread: 0.18},
	{ID: "zixiao_thunder_rod", Name: "紫霄引雷杖", Element: "thunder", Damage: 32, Cooldown: 0.35, Speed: 18.0, Pellets: 1, Spread: 0.02},
	{ID: "qinglian_jade_bow", Name: "青莲玉灵弓", Element: "jade", Damage: 23, Cooldown: 0.27, Speed: 15.5, Pellets: 2, Spread: 0.10},
}

type RelicSpec struct {
	ID   string
	Name string
	Cost int
	Desc string
}

var RelicPool = []RelicSpec{
	{ID: "twin_coin", Name: "双钱连珠符", Cost: 45, Desc: "灵铳额外发射1枚铜钱弹"},
	{ID: "roll_bomb", Name: "翻滚留雷符", Cost: 40, Desc: "翻滚起点留下爆竹阵雷"},
	{ID: "synergy_amp", Name: "五行共振印", Cost: 50, Desc: "跨人元素连携伤害 +45%"},
	{ID: "rapid_talisman", Name: "疾火攻速符", Cost: 45, Desc: "全武器射速 +20%"},
	{ID: "jade_shield", Name: "护体玉清盾", Cost: 35, Desc: "每殿开始获得 35 点护盾"},
	{ID: "vamp_ingot", Name: "聚宝回春匣", Cost: 40, Desc: "每次击杀回复 4 点生命"},
}

var RoomNames = []string{
	"红灯笼前廊",
	"招财铜钱库",
	"紫霄符阵堂 · 金锣舞狮将",
	"爆竹演武厅",
	"镇宫大殿 · 年兽财神王",
}

var FloorBgKeys = []string{
	"ui/dungeon_red_lantern_corridor_bg.png",
	"ui/dungeon_f2_coin_vault_bg.png",
	"ui/dungeon_f3_thunder_hall_bg.png",
	"ui/dungeon_f4_firework_arena_bg.png",
	"ui/dungeon_f5_boss_palace_bg.png",
}

type HeroSpec struct {
	ID           string
	Name         string
	WeaponIdx    int
	MaxHP        float64
	StartShield  float64
	StartBlanks  int
	StartKeys    int
	ShopDiscount float64
	CoinMult     float64
}

var HeroCatalog = map[string]HeroSpec{
	"daoist_gunner":  {ID: "daoist_gunner", Name: "灵铳道长", WeaponIdx: 0, MaxHP: 120, StartShield: 25, StartBlanks: 2, StartKeys: 1, ShopDiscount: 1.0, CoinMult: 1.0},
	"coin_ranger":    {ID: "coin_ranger", Name: "铜钱侠女", WeaponIdx: 1, MaxHP: 115, StartShield: 0, StartBlanks: 2, StartKeys: 1, ShopDiscount: 0.85, CoinMult: 1.05},
	"thunder_master": {ID: "thunder_master", Name: "雷法天师", WeaponIdx: 2, MaxHP: 115, StartShield: 10, StartBlanks: 3, StartKeys: 1, ShopDiscount: 1.0, CoinMult: 1.0},
	"jade_archer":    {ID: "jade_archer", Name: "御宠道童", WeaponIdx: 3, MaxHP: 120, StartShield: 0, StartBlanks: 2, StartKeys: 2, ShopDiscount: 1.0, CoinMult: 1.20},
}

func resolveHeroSpec(heroID string, slot int) HeroSpec {
	if h, ok := HeroCatalog[heroID]; ok {
		return h
	}
	order := []string{"daoist_gunner", "coin_ranger", "thunder_master", "jade_archer"}
	return HeroCatalog[order[slot%len(order)]]
}

type PlayerEntity struct {
	AccountID              string
	Nickname               string
	HeroID                 string
	SkinID                 string
	PetID                  string
	X, Y                   float64
	VX, VY                 float64
	FacingX, FacingY       float64
	HP, MaxHP              float64
	Shield                 float64
	Blanks                 int
	Keys                   int
	ShopDiscount           float64
	CoinMult               float64
	ShopSkippedWave        int
	WeaponIdx              int
	WeaponTier             int // 1=凡, 2=灵, 3=仙, 4=祥瑞
	AutoAim                bool
	FireCooldown           float64
	RollLeft               float64
	IFrameLeft             float64
	RollCooldown           float64
	RollDirX, RollDirY     float64
	PostRollVulnerableLeft float64
	Downed                 bool
	RescuingID             string
	RescueProgress         float64
	Input                  protocol.ClientInput
	Connected              bool
	Conn                   *ws.Conn
	Relics                 []string
	SealedRelics           []string
	Kills                  int
	Coins                  int
	Synergies              int
}

type EnemyEntity struct {
	ID              string
	Archetype       string
	Name            string
	IsBoss          bool
	BossPhase       int
	BossPatternCD   float64
	BossSpiralAngle float64
	CanSplit        bool
	X, Y            float64
	HP, MaxHP       float64
	BaseSpeed       float64
	Brain           ai.EnemyBrainState
	ElementMark     string
	ElementOwnerID  string
	ElementMarkLeft float64
}

type BulletEntity struct {
	ID        string
	OwnerType string
	OwnerID   string
	Element   string
	X, Y      float64
	VX, VY    float64
	Damage    float64
	TTL       float64
}

type PropEntity struct {
	ID     string
	Kind   string // "pillar" | "firecracker_barrel" | "hazard_zone" | "portal" | "spirit_shop" | "fortune_altar" | "table_up" | "table_flipped" | "chest_closed" | "chest_open" | "pickup_heart" | "pickup_armor" | "pickup_key" | "pickup_blank" | "pickup_upgrade"
	X, Y   float64
	Radius float64
	HP     float64
	MaxHP  float64
	Active bool
	TTL    float64
	Damage float64
}

type Room struct {
	mu               sync.Mutex
	ID               string
	HostAccountID    string
	MaxPlayers       int
	ThemeID          string
	SharedDLCID      string
	Template         protocol.PveTemplateConfig
	Status           string // "waiting" | "running" | "victory" | "defeat"
	Phase            string // "combat" | "intermission" | "boss" | "victory" | "defeat"
	PortalOpen       bool
	IntermissionLeft float64
	Tick             int64
	Wave             int
	MaxWaves         int
	StartedAt        time.Time
	FeverCombo       int
	FeverDecayLeft   float64
	FeverLeft        float64
	SynergyCount     int
	MacroPlan        ai.MacroPlan
	LastMacroReqAt   time.Time
	MacroInFlight    bool

	Players    []*PlayerEntity
	Enemies    []*EnemyEntity
	Bullets    []*BulletEntity
	Props      []*PropEntity
	ShopOffers []protocol.ShopOfferView
	Events     []protocol.CombatEventView
	NextSeqID  int64
	RNG        *rand.Rand
	SlowBrain  *ai.SlowBrain
	CallbackFn func(protocol.SettlementReport)

	stopCh chan struct{}
	once   sync.Once
}

func NewRoom(id string, req protocol.CreateRoomRequest, slowBrain *ai.SlowBrain, cb func(protocol.SettlementReport)) *Room {
	maxP := req.MaxPlayers
	if maxP < 1 || maxP > 4 {
		maxP = 4
	}
	tpl := protocol.ClampTemplate(req.Template)
	if tpl.Code == "" {
		tpl.Code = protocol.DefaultTemplate().Code
	}
	r := &Room{
		ID:            id,
		HostAccountID: req.HostAccountID,
		MaxPlayers:    maxP,
		ThemeID:       req.ThemeID,
		SharedDLCID:   req.SharedDLCID,
		Template:      tpl,
		Status:        "waiting",
		Phase:         "combat",
		Wave:          1,
		MaxWaves:      len(RoomNames),
		RNG:           rand.New(rand.NewSource(time.Now().UnixNano())),
		SlowBrain:     slowBrain,
		CallbackFn:    cb,
		stopCh:        make(chan struct{}),
		MacroPlan: ai.MacroPlan{
			Directive: "FLANK_PRESSURE",
			Source:    "local_heuristic_strategist",
			Callout:   "红灯笼地宫已启，诸位道友小心弹幕！",
		},
	}
	r.initArenaPropsLocked()
	return r
}

func (r *Room) initArenaPropsLocked() {
	r.Props = []*PropEntity{
		{ID: "pillar_nw", Kind: "pillar", X: -7.5, Y: 4.0, Radius: 1.3, Active: true},
		{ID: "pillar_ne", Kind: "pillar", X: 7.5, Y: 4.0, Radius: 1.3, Active: true},
		{ID: "pillar_sw", Kind: "pillar", X: -7.5, Y: -4.0, Radius: 1.3, Active: true},
		{ID: "pillar_se", Kind: "pillar", X: 7.5, Y: -4.0, Radius: 1.3, Active: true},
		{ID: "table_left", Kind: "table_up", X: -3.2, Y: -2.6, Radius: 1.1, HP: 90, MaxHP: 90, Active: true},
		{ID: "table_right", Kind: "table_up", X: 3.2, Y: -2.6, Radius: 1.1, HP: 90, MaxHP: 90, Active: true},
		{ID: "barrel_left", Kind: "firecracker_barrel", X: -4.8, Y: 0.8, Radius: 0.9, Active: true},
		{ID: "barrel_right", Kind: "firecracker_barrel", X: 4.8, Y: 0.8, Radius: 0.9, Active: true},
		{ID: "north_portal", Kind: "portal", X: 0.0, Y: 7.8, Radius: 1.6, Active: false},
		{ID: "spirit_shop_npc", Kind: "spirit_shop", X: 0.0, Y: 0.0, Radius: 1.4, Active: false},
		{ID: "fortune_altar", Kind: "fortune_altar", X: -4.2, Y: -3.6, Radius: 1.2, Active: false},
		{ID: "room_chest", Kind: "chest_closed", X: 4.2, Y: -3.6, Radius: 1.2, Active: false},
	}
}

func (r *Room) Summary() protocol.RoomSummary {
	r.mu.Lock()
	defer r.mu.Unlock()
	return protocol.RoomSummary{
		RoomID:       r.ID,
		HostID:       r.HostAccountID,
		PlayerCount:  len(r.Players),
		MaxPlayers:   r.MaxPlayers,
		Wave:         r.Wave,
		MaxWaves:     r.MaxWaves,
		Status:       r.Status,
		TemplateCode: r.Template.Code,
		ThemeID:      r.ThemeID,
	}
}

func (r *Room) CanQuickJoin(templateCode string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Status != "waiting" && r.Status != "running" {
		return false
	}
	if len(r.Players) >= r.MaxPlayers {
		return false
	}
	if templateCode != "" && r.Template.Code != templateCode {
		return false
	}
	return true
}

func (r *Room) StartLoop() {
	go func() {
		ticker := time.NewTicker(time.Second / TickRateHz)
		defer ticker.Stop()
		for {
			select {
			case <-r.stopCh:
				return
			case <-ticker.C:
				snap := r.Step(TickDT, time.Now())
				if snap != nil {
					r.broadcastSnapshot(*snap)
				}
			}
		}
	}()
}

func (r *Room) Close() {
	r.once.Do(func() {
		close(r.stopCh)
	})
}

func (r *Room) JoinOrReconnect(ticket protocol.TicketPayload, conn *ws.Conn) (*PlayerEntity, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, p := range r.Players {
		if p.AccountID == ticket.AccountID {
			if p.Conn != nil && p.Conn != conn {
				_ = p.Conn.Close()
			}
			p.Conn = conn
			p.Connected = true
			return p, nil
		}
	}
	if len(r.Players) >= r.MaxPlayers {
		return nil, fmt.Errorf("room %s is full", r.ID)
	}
	slot := len(r.Players)
	hero := resolveHeroSpec(ticket.HeroID, slot)
	p := &PlayerEntity{
		AccountID:    ticket.AccountID,
		Nickname:     ticket.Nickname,
		HeroID:       hero.ID,
		SkinID:       ticket.SkinID,
		PetID:        ticket.PetID,
		X:            -3.0 + float64(slot)*2.0,
		Y:            -6.5,
		FacingX:      0,
		FacingY:      1,
		HP:           hero.MaxHP,
		MaxHP:        hero.MaxHP,
		Shield:       hero.StartShield,
		Blanks:       hero.StartBlanks,
		Keys:         hero.StartKeys,
		ShopDiscount: hero.ShopDiscount,
		CoinMult:     hero.CoinMult,
		WeaponIdx:    hero.WeaponIdx,
		WeaponTier:   1,
		AutoAim:      true, // Mobile-friendly auto-aim enabled by default; manual aim overrides automatically
		Connected:    true,
		Conn:         conn,
		Coins:        30, // Starter pocket coins for instant shop fun
	}
	r.Players = append(r.Players, p)
	if r.Status == "waiting" {
		r.Status = "running"
		r.StartedAt = time.Now()
		r.spawnWaveLocked(1)
	}
	return p, nil
}

func (r *Room) Disconnect(accountID string, conn *ws.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.Players {
		if p.AccountID == accountID && p.Conn == conn {
			p.Connected = false
			p.Conn = nil
		}
	}
}

func (r *Room) ApplyInput(accountID string, in protocol.ClientInput) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.findPlayerLocked(accountID)
	if p == nil {
		return
	}
	switch in.Type {
	case "switch_weapon":
		if in.WeaponIndex >= 0 && in.WeaponIndex < len(WeaponCatalog) {
			p.WeaponIdx = in.WeaponIndex
		} else {
			p.WeaponIdx = (p.WeaponIdx + 1) % len(WeaponCatalog)
		}
		return
	case "auto_aim":
		p.AutoAim = in.AutoAim
		return
	case "shop_buy":
		r.handleShopBuyLocked(p, in.ShopItemID)
		return
	case "shop_reroll":
		r.handleShopRerollLocked(p)
		return
	case "shop_seal":
		r.handleShopSealLocked(p, in.SealRelicID)
		return
	case "shop_skip":
		r.handleShopSkipLocked(p)
		return
	case "use_altar":
		r.handleFortuneAltarLocked(p)
		return
	case "use_blank":
		r.handleUseBlankLocked(p)
		return
	case "flip_table":
		r.handleFlipTableLocked(p)
		return
	case "open_chest":
		r.handleOpenChestLocked(p)
		return
	case "select_hero":
		if h, ok := HeroCatalog[in.HeroID]; ok && r.Wave <= 1 {
			p.HeroID = h.ID
			p.WeaponIdx = h.WeaponIdx
			p.ShopDiscount = h.ShopDiscount
			p.CoinMult = h.CoinMult
			r.emitEventLocked("shop", p.X, p.Y, p.Nickname+" 切换道友："+h.Name, 1)
		}
		return
	case "next_room":
		if r.Phase == "intermission" && r.PortalOpen {
			r.advanceToNextRoomLocked()
		}
		return
	default:
		in.MoveX = clampUnit(in.MoveX)
		in.MoveY = clampUnit(in.MoveY)
		in.AimX = clampUnit(in.AimX)
		in.AimY = clampUnit(in.AimY)
		p.Input = in
	}
}

func (r *Room) emitEventLocked(kind string, x, y float64, text string, value int) {
	r.NextSeqID++
	r.Events = append(r.Events, protocol.CombatEventView{
		ID:    r.NextSeqID,
		Kind:  kind,
		X:     round2(x),
		Y:     round2(y),
		Text:  text,
		Value: value,
	})
	if len(r.Events) > 24 {
		r.Events = r.Events[len(r.Events)-24:]
	}
}

func (r *Room) spawnWaveLocked(wave int) {
	r.Wave = wave
	r.PortalOpen = false
	r.IntermissionLeft = 0
	r.ShopOffers = nil
	r.Bullets = r.Bullets[:0]
	r.initArenaPropsLocked()

	// Refresh Jade Shield relic, replenish Blanks >= 2 per floor (EtG signature), & reposition alive players at south gate
	for idx, p := range r.Players {
		if hasRelic(p.Relics, "jade_shield") && !p.Downed {
			p.Shield = math.Max(p.Shield, 35)
		}
		if wave > 1 && !p.Downed {
			if p.Blanks < 2 {
				p.Blanks = 2
			}
			p.X = -3.0 + float64(idx)*2.0
			p.Y = -6.8
		}
	}

	// Room 5 is the multi-phase Final Boss encounter!
	if wave >= r.MaxWaves {
		r.Phase = "boss"
		r.NextSeqID++
		squadScale := 0.8 + 0.35*float64(maxInt(1, len(r.Players)))
		bossHP := math.Round(720.0 * squadScale * r.Template.EnemyHPScale)
		r.Enemies = []*EnemyEntity{
			{
				ID:            fmt.Sprintf("boss_%d", r.NextSeqID),
				Archetype:     "nian_wealth_boss",
				Name:          "镇宫年兽·招财机关王",
				IsBoss:        true,
				BossPhase:     1,
				BossPatternCD: 2.2,
				X:             0,
				Y:             4.8,
				HP:            bossHP,
				MaxHP:         bossHP,
				BaseSpeed:     3.2 * r.Template.EnemySpeedScale,
			},
		}
		r.emitEventLocked("boss_phase", 0, 4.8, "镇宫年兽·招财机关王降临！", 1)
		return
	}

	// Room 3 features Mid-Boss Clockwork Gilded Dancing Lion Automaton + escorts!
	r.Phase = "combat"
	squadHPScale := 0.62 + 0.24*float64(maxInt(1, len(r.Players)))
	if wave == 3 {
		r.NextSeqID++
		midBossHP := math.Round(340.0 * (0.75 + 0.30*float64(maxInt(1, len(r.Players)))) * r.Template.EnemyHPScale)
		r.Enemies = append(r.Enemies, &EnemyEntity{
			ID:            fmt.Sprintf("midboss_%d", r.NextSeqID),
			Archetype:     "gilded_gatling_lion",
			Name:          "金锣舞狮机关将",
			IsBoss:        true,
			BossPhase:     1,
			BossPatternCD: 2.4,
			X:             0,
			Y:             5.0,
			HP:            midBossHP,
			MaxHP:         midBossHP,
			BaseSpeed:     3.0 * r.Template.EnemySpeedScale,
		})
		r.emitEventLocked("boss_phase", 0, 5.0, "紫霄中段守关：金锣舞狮机关将现身！", 1)
	}
	baseCount := int(math.Round(float64(2+wave) * r.Template.SpawnRateScale))
	if wave == 3 {
		baseCount = maxInt(2, baseCount-2)
	}
	if baseCount < 2 {
		baseCount = 2
	}
	if baseCount > 10 {
		baseCount = 10
	}
	for i := 0; i < baseCount; i++ {
		r.NextSeqID++
		archetype := "lantern_guard"
		name := "红灯傀儡"
		hp := (82.0 + float64(wave)*14.0) * squadHPScale * r.Template.EnemyHPScale
		spd := 3.5 * r.Template.EnemySpeedScale
		canSplit := false
		if i == 0 && wave >= 2 {
			archetype = "wealth_guardian_elite"
			name = "聚宝铜钱将"
			hp = (165.0 + float64(wave)*25.0) * squadHPScale * r.Template.EnemyHPScale
			spd = 4.0 * r.Template.EnemySpeedScale
		} else if i == 1 && wave >= 1 {
			archetype = "shotgun_bronze"
			name = "铜钱散弹傀儡"
			hp = (96.0 + float64(wave)*14.0) * squadHPScale * r.Template.EnemyHPScale
			spd = 3.1 * r.Template.EnemySpeedScale
		} else if i == 2 && wave >= 2 {
			archetype = "slime_ingot"
			name = "聚宝分身元宝怪"
			hp = (88.0 + float64(wave)*12.0) * squadHPScale * r.Template.EnemyHPScale
			spd = 3.6 * r.Template.EnemySpeedScale
			canSplit = true
		} else if i%2 == 1 && wave >= 3 {
			archetype = "talisman_mage"
			name = "八卦符阵法师"
			hp = (98.0 + float64(wave)*12.0) * squadHPScale * r.Template.EnemyHPScale
			spd = 3.4 * r.Template.EnemySpeedScale
		} else if i%3 == 0 && wave >= 2 {
			archetype = "firecracker_imp"
			name = "爆竹童子"
			hp = 92.0 * squadHPScale * r.Template.EnemyHPScale
			spd = 4.4 * r.Template.EnemySpeedScale
		}
		r.Enemies = append(r.Enemies, &EnemyEntity{
			ID:        fmt.Sprintf("e_%d_%d", wave, r.NextSeqID),
			Archetype: archetype,
			Name:      name,
			CanSplit:  canSplit,
			X:         -8.0 + float64(i)*3.2,
			Y:         5.2 + float64(i%2)*1.5,
			HP:        hp,
			MaxHP:     hp,
			BaseSpeed: spd,
		})
	}
}

func (r *Room) enterIntermissionLocked() {
	r.Phase = "intermission"
	r.PortalOpen = true
	r.IntermissionLeft = IntermissionTimeoutSec
	r.Bullets = r.Bullets[:0]
	for _, prop := range r.Props {
		if prop.Kind == "portal" || prop.Kind == "spirit_shop" || prop.Kind == "fortune_altar" || prop.Kind == "chest_closed" {
			prop.Active = true
		}
	}
	r.generateShopOffersLocked(nil)
	r.emitEventLocked("room_clear", 0, 2.0, fmt.Sprintf("「%s」已肃清！灵商铺与聚宝宝箱已现", r.currentRoomNameLocked()), r.Wave)
}

func (r *Room) generateShopOffersLocked(sealed []string) {
	offers := []protocol.ShopOfferView{
		{ID: "heal_lantern", Name: "新春回春灯笼", Kind: "heal", Cost: 25, Desc: "回复 50 点生命并扶起倒地队友"},
		{ID: "upgrade_weapon", Name: "灵铳符文升阶", Kind: "upgrade", Cost: 45, Desc: "当前武器品阶+1，伤害 +22%"},
	}
	candidates := make([]RelicSpec, 0, len(RelicPool))
	for _, rel := range RelicPool {
		if !hasRelic(sealed, rel.ID) {
			candidates = append(candidates, rel)
		}
	}
	if len(candidates) == 0 {
		candidates = RelicPool
	}
	r.RNG.Shuffle(len(candidates), func(i, j int) { candidates[i], candidates[j] = candidates[j], candidates[i] })
	limit := 2
	if len(candidates) < limit {
		limit = len(candidates)
	}
	for i := 0; i < limit; i++ {
		rel := candidates[i]
		offers = append(offers, protocol.ShopOfferView{
			ID:   rel.ID,
			Name: rel.Name,
			Kind: "relic",
			Cost: rel.Cost,
			Desc: rel.Desc,
		})
	}
	r.ShopOffers = offers
}

func (r *Room) handleShopBuyLocked(p *PlayerEntity, itemID string) {
	if r.Phase != "intermission" {
		return
	}
	for i := range r.ShopOffers {
		off := &r.ShopOffers[i]
		if off.ID != itemID || off.Sold {
			continue
		}
		cost := off.Cost
		if off.Kind == "upgrade" {
			if p.WeaponTier >= 4 {
				return
			}
			cost = 45 * p.WeaponTier
		}
		if p.ShopDiscount > 0 && p.ShopDiscount < 1.0 {
			cost = maxInt(1, int(math.Round(float64(cost)*p.ShopDiscount)))
		}
		if p.Coins < cost {
			return
		}
		p.Coins -= cost
		switch off.Kind {
		case "heal":
			p.HP = math.Min(p.MaxHP, p.HP+50)
			for _, ally := range r.Players {
				if ally.Downed {
					ally.Downed = false
					ally.HP = ally.MaxHP * 0.5
				}
			}
			r.emitEventLocked("shop", p.X, p.Y, p.Nickname+" 点亮回春灯笼 +50HP", 50)
		case "upgrade":
			p.WeaponTier++
			r.emitEventLocked("shop", p.X, p.Y, fmt.Sprintf("%s 武器升阶至 T%d！", p.Nickname, p.WeaponTier), p.WeaponTier)
		case "relic":
			if !hasRelic(p.Relics, off.ID) {
				p.Relics = append(p.Relics, off.ID)
				if off.ID == "jade_shield" {
					p.Shield = math.Max(p.Shield, 35)
				}
				off.Sold = true
				r.emitEventLocked("shop", p.X, p.Y, p.Nickname+" 获得法宝「"+off.Name+"」", 1)
			}
		}
		return
	}
}

func (r *Room) handleShopRerollLocked(p *PlayerEntity) {
	if r.Phase != "intermission" || p.Coins < 15 {
		return
	}
	p.Coins -= 15
	r.generateShopOffersLocked(p.SealedRelics)
	r.emitEventLocked("shop", p.X, p.Y, p.Nickname+" 重随了灵商铺法宝", 15)
}

func (r *Room) handleShopSealLocked(p *PlayerEntity, relicID string) {
	if r.Phase != "intermission" || relicID == "" || p.Coins < 10 {
		return
	}
	if !hasRelic(p.SealedRelics, relicID) {
		p.Coins -= 10
		p.SealedRelics = append(p.SealedRelics, relicID)
		r.generateShopOffersLocked(p.SealedRelics)
		r.emitEventLocked("shop", p.X, p.Y, "已封印法宝词条，后续不再刷新", 10)
	}
}

// handleFortuneAltarLocked implements the high-risk/high-reward Fortune Altar:
// sacrifice 25 HP (never lethal, requires HP > 40) to gain +55 coins and +3 Team Fever combo.
func (r *Room) handleFortuneAltarLocked(p *PlayerEntity) {
	if r.Phase != "intermission" || p.Downed || p.HP <= 40 {
		return
	}
	var altar *PropEntity
	for _, prop := range r.Props {
		if prop.Kind == "fortune_altar" && prop.Active {
			altar = prop
			break
		}
	}
	if altar == nil {
		return
	}
	altar.Active = false
	p.HP -= 25
	p.Coins += 55
	r.FeverCombo += 3
	r.FeverDecayLeft = FeverComboDecaySec
	r.emitEventLocked("shop", altar.X, altar.Y, p.Nickname+" 祭献气血引动招财祭坛！+55铜钱", 55)
}

// handleShopSkipLocked allows skipping intermission shop once per floor for +20 bonus coins (Hades/Brotato/EtG style).
func (r *Room) handleShopSkipLocked(p *PlayerEntity) {
	if r.Phase != "intermission" || p.ShopSkippedWave == r.Wave {
		return
	}
	p.ShopSkippedWave = r.Wave
	p.Coins += 20
	r.emitEventLocked("shop", p.X, p.Y, p.Nickname+" 跳过灵商铺 +20 铜钱", 20)
}

// handleUseBlankLocked triggers Enter the Gungeon's signature Blank (镇邪空响符):
// destroys ALL enemy bullets on screen, knocks back & briefly exposes nearby enemies.
func (r *Room) handleUseBlankLocked(p *PlayerEntity) {
	if p.Downed || p.Blanks <= 0 {
		return
	}
	p.Blanks--
	cleared := 0
	kept := r.Bullets[:0]
	for _, b := range r.Bullets {
		if b.OwnerType == "enemy" {
			cleared++
			continue
		}
		kept = append(kept, b)
	}
	r.Bullets = kept
	for _, e := range r.Enemies {
		dx, dy := e.X-p.X, e.Y-p.Y
		d := math.Hypot(dx, dy)
		if d < 9.0 {
			if d < 0.01 {
				dx, dy, d = 0, 1, 1
			}
			e.X = clampRange(e.X+(dx/d)*2.4, -ArenaHalfW+1.2, ArenaHalfW-1.2)
			e.Y = clampRange(e.Y+(dy/d)*2.4, -ArenaHalfH+1.2, ArenaHalfH-1.2)
			if e.Brain.ExposedLeft < 0.85 {
				e.Brain.ExposedLeft = 0.85
			}
		}
	}
	r.emitEventLocked("blank", p.X, p.Y, fmt.Sprintf("%s 震响镇邪空响符！清空 %d 发弹幕", p.Nickname, cleared), cleared)
}

// handleFlipTableLocked triggers Enter the Gungeon's signature Table Flip cover mechanic.
func (r *Room) handleFlipTableLocked(p *PlayerEntity) {
	if p.Downed {
		return
	}
	var best *PropEntity
	bestD := 4.0
	for _, prop := range r.Props {
		if prop.Kind == "table_up" && prop.Active {
			d := math.Hypot(prop.X-p.X, prop.Y-p.Y)
			if d < bestD {
				bestD = d
				best = prop
			}
		}
	}
	if best == nil {
		return
	}
	best.Kind = "table_flipped"
	best.HP = 90
	best.MaxHP = 90
	r.emitEventLocked("table_flip", best.X, best.Y, p.Nickname+" 翻桌成盾！可挡敌弹", 90)
}

// handleOpenChestLocked opens the floor Fortune Treasure Chest with 1 Key (or 35 coins if 0 keys).
func (r *Room) handleOpenChestLocked(p *PlayerEntity) {
	if p.Downed {
		return
	}
	var chest *PropEntity
	for _, prop := range r.Props {
		if prop.Kind == "chest_closed" && prop.Active {
			chest = prop
			break
		}
	}
	if chest == nil {
		return
	}
	if p.Keys > 0 {
		p.Keys--
	} else if p.Coins >= 35 {
		p.Coins -= 35
	} else {
		return
	}
	chest.Kind = "chest_open"
	p.Coins += 25
	// Grant an unowned relic or weapon upgrade
	granted := ""
	for _, rel := range RelicPool {
		if !hasRelic(p.Relics, rel.ID) {
			p.Relics = append(p.Relics, rel.ID)
			if rel.ID == "jade_shield" {
				p.Shield = math.Max(p.Shield, 35)
			}
			granted = "法宝「" + rel.Name + "」"
			break
		}
	}
	if granted == "" && p.WeaponTier < 4 {
		p.WeaponTier++
		granted = fmt.Sprintf("武器升阶 T%d", p.WeaponTier)
	}
	if granted == "" {
		p.Blanks++
		granted = "镇邪空响符 +1"
	}
	r.emitEventLocked("chest", chest.X, chest.Y, p.Nickname+" 开启聚宝宝箱："+granted+" +25铜钱！", 25)
}

// activeWeaponSynergy checks Enter the Gungeon style Weapon x Relic hidden synergies.
func activeWeaponSynergy(weaponID string, relics []string) (name string, dmgMult float64, extraPellets int, healOnHit float64) {
	switch {
	case weaponID == "rune_spirit_gun" && hasRelic(relics, "twin_coin"):
		return "招财连珠共鸣", 1.25, 1, 0
	case weaponID == "copper_coin_darts" && hasRelic(relics, "rapid_talisman"):
		return "万钱骤雨共鸣", 1.15, 2, 0
	case weaponID == "zixiao_thunder_rod" && hasRelic(relics, "synergy_amp"):
		return "九霄天雷共鸣", 1.35, 0, 0
	case weaponID == "qinglian_jade_bow" && hasRelic(relics, "vamp_ingot"):
		return "青莲生息共鸣", 1.20, 0, 2.5
	default:
		return "", 1.0, 0, 0
	}
}

// ExportSoloSuspendSnapshot exports a compact flat JSON suspend payload for mid-run solo save/resume.
func (r *Room) ExportSoloSuspendSnapshot(accountID string) (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.findPlayerLocked(accountID)
	if p == nil {
		return nil, fmt.Errorf("player_not_in_room")
	}
	return map[string]any{
		"room_id":       r.ID,
		"template_code": r.Template.Code,
		"wave":          r.Wave,
		"phase":         r.Phase,
		"hp":            round2(p.HP),
		"max_hp":        round2(p.MaxHP),
		"shield":        round2(p.Shield),
		"weapon_idx":    p.WeaponIdx,
		"weapon_tier":   p.WeaponTier,
		"coins":         p.Coins,
		"relics":        append([]string(nil), p.Relics...),
		"sealed_relics": append([]string(nil), p.SealedRelics...),
	}, nil
}

func (r *Room) advanceToNextRoomLocked() {
	if r.Wave < r.MaxWaves {
		r.spawnWaveLocked(r.Wave + 1)
	}
}

func (r *Room) Step(dt float64, now time.Time) *protocol.RoomSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.Status != "running" {
		return nil
	}
	r.Tick++
	// Clear per-tick transient combat popups from previous tick
	r.Events = r.Events[:0]

	if r.FeverLeft > 0 {
		r.FeverLeft -= dt
		if r.FeverLeft <= 0 {
			r.FeverLeft = 0
			r.FeverCombo = 0
		}
	} else if r.FeverDecayLeft > 0 {
		r.FeverDecayLeft -= dt
		if r.FeverDecayLeft <= 0 {
			r.FeverCombo = 0
		}
	}

	// Update temporary hazard zones (apply periodic damage to enemies/players inside)
	for _, prop := range r.Props {
		if prop.Kind == "hazard_zone" && prop.Active {
			prop.TTL -= dt
			if prop.Damage > 0 && r.Tick%10 == 0 {
				for _, p := range r.Players {
					if !p.Downed && p.IFrameLeft <= 0 && math.Hypot(p.X-prop.X, p.Y-prop.Y) < prop.Radius {
						r.damagePlayerLocked(p, prop.Damage)
					}
				}
			}
			if prop.TTL <= 0 {
				prop.Active = false
			}
		}
	}

	r.stepPlayersLocked(dt)

	if r.Phase == "intermission" {
		r.IntermissionLeft -= dt
		// Check if any player walked into North Portal or countdown finished
		portalTriggered := r.IntermissionLeft <= 0
		for _, p := range r.Players {
			if !p.Downed && math.Hypot(p.X-0.0, p.Y-7.8) < 1.8 {
				portalTriggered = true
				break
			}
		}
		if portalTriggered {
			r.advanceToNextRoomLocked()
		}
		snap := r.buildSnapshotLocked()
		return &snap
	}

	r.stepEnemiesLocked(dt)
	r.stepBulletsLocked(dt)
	r.maybeRequestSlowBrainLocked(now)

	if len(r.Enemies) == 0 {
		if r.Wave < r.MaxWaves {
			r.enterIntermissionLocked()
		} else {
			r.finishLocked("victory", now)
		}
	} else if r.allPlayersDownedLocked() {
		r.finishLocked("defeat", now)
	}

	snap := r.buildSnapshotLocked()
	return &snap
}

func (r *Room) stepPlayersLocked(dt float64) {
	for _, p := range r.Players {
		if p.Downed {
			p.VX, p.VY = 0, 0
			continue
		}
		if p.FireCooldown > 0 {
			p.FireCooldown -= dt
		}
		if p.RollCooldown > 0 {
			p.RollCooldown -= dt
		}
		if p.PostRollVulnerableLeft > 0 {
			p.PostRollVulnerableLeft -= dt
			if p.PostRollVulnerableLeft < 0 {
				p.PostRollVulnerableLeft = 0
			}
		}

		// Dodge roll with i-frames + post-roll vulnerable window + optional Roll Bomb relic
		if p.Input.DodgeRoll && p.RollCooldown <= 0 && p.RollLeft <= 0 {
			dx, dy := p.Input.MoveX, p.Input.MoveY
			if math.Hypot(dx, dy) < 0.1 {
				dx, dy = p.FacingX, p.FacingY
			}
			n := math.Hypot(dx, dy)
			if n < 0.01 {
				dx, dy = 0, 1
			} else {
				dx, dy = dx/n, dy/n
			}
			if hasRelic(p.Relics, "roll_bomb") {
				r.detonateFirecrackerBarrelLocked(p.X, p.Y, p.AccountID)
			}
			p.RollDirX, p.RollDirY = dx, dy
			p.RollLeft = DodgeRollDurSec
			p.IFrameLeft = DodgeIFrameDurSec
			p.RollCooldown = DodgeCooldownSec
			p.Input.DodgeRoll = false
		}

		if p.RollLeft > 0 {
			wasInvuln := p.IFrameLeft > 0
			p.RollLeft -= dt
			if p.IFrameLeft > 0 {
				p.IFrameLeft -= dt
				if p.IFrameLeft <= 0 && wasInvuln {
					p.IFrameLeft = 0
					p.PostRollVulnerableLeft = PostRollVulnWindowSec
				}
			}
			p.VX = p.RollDirX * 10.8
			p.VY = p.RollDirY * 10.8
		} else {
			spd := 6.4
			if r.FeverLeft > 0 {
				spd = 7.2
			}
			p.VX = p.Input.MoveX * spd
			p.VY = p.Input.MoveY * spd
			if math.Hypot(p.Input.MoveX, p.Input.MoveY) > 0.1 {
				n := math.Hypot(p.Input.MoveX, p.Input.MoveY)
				p.FacingX, p.FacingY = p.Input.MoveX/n, p.Input.MoveY/n
			}
		}

		p.X = clampRange(p.X+p.VX*dt, -ArenaHalfW+1, ArenaHalfW-1)
		p.Y = clampRange(p.Y+p.VY*dt, -ArenaHalfH+1, ArenaHalfH-1)

		// Auto-collect floor pickups on walk-over (EtG Heart Peach / Jade Armor / Gold Key / Blank / Weapon Crate)
		for _, prop := range r.Props {
			if !prop.Active || math.Hypot(p.X-prop.X, p.Y-prop.Y) > 1.45 {
				continue
			}
			switch prop.Kind {
			case "pickup_heart":
				if p.HP < p.MaxHP {
					prop.Active = false
					p.HP = math.Min(p.MaxHP, p.HP+30)
					r.emitEventLocked("pickup", prop.X, prop.Y, p.Nickname+" 拾取仙桃 +30HP", 30)
				}
			case "pickup_armor":
				prop.Active = false
				p.Shield += 25
				r.emitEventLocked("pickup", prop.X, prop.Y, p.Nickname+" 拾取护体玉甲 +25护盾", 25)
			case "pickup_key":
				prop.Active = false
				p.Keys++
				r.emitEventLocked("pickup", prop.X, prop.Y, p.Nickname+" 拾取招财金钥匙 +1", 1)
			case "pickup_blank":
				prop.Active = false
				p.Blanks++
				r.emitEventLocked("pickup", prop.X, prop.Y, p.Nickname+" 拾取镇邪空响符 +1", 1)
			case "pickup_upgrade":
				prop.Active = false
				if p.WeaponTier < 4 {
					p.WeaponTier++
					r.emitEventLocked("pickup", prop.X, prop.Y, fmt.Sprintf("%s 拾取符匣武器升至 T%d！", p.Nickname, p.WeaponTier), p.WeaponTier)
				} else {
					p.Coins += 35
					r.emitEventLocked("pickup", prop.X, prop.Y, p.Nickname+" 拾取满阶符匣 +35铜钱", 35)
				}
			}
		}

		// Rescue downed teammate
		p.RescuingID = ""
		if p.Input.Rescue && p.RollLeft <= 0 {
			for _, ally := range r.Players {
				if ally.AccountID != p.AccountID && ally.Downed && math.Hypot(ally.X-p.X, ally.Y-p.Y) <= RescueRange {
					p.RescuingID = ally.AccountID
					ally.RescueProgress += dt
					if ally.RescueProgress >= RescueDurationSec {
						ally.Downed = false
						ally.HP = ally.MaxHP * 0.5
						ally.RescueProgress = 0
						p.RescuingID = ""
						r.emitEventLocked("rescue", ally.X, ally.Y, p.Nickname+" 救起 "+ally.Nickname+"！", 1)
					}
					break
				}
			}
		}

		// Firing weapon with mobile smart auto-aim fallback
		if p.Input.Fire && p.RollLeft <= 0 && p.RescuingID == "" && p.FireCooldown <= 0 {
			w := WeaponCatalog[p.WeaponIdx%len(WeaponCatalog)]
			cd := w.Cooldown
			tierMult := 1.0 + 0.22*float64(maxInt(0, p.WeaponTier-1))
			_, synDmgMult, synExtraPellets, _ := activeWeaponSynergy(w.ID, p.Relics)
			dmg := w.Damage * tierMult * synDmgMult
			if hasRelic(p.Relics, "rapid_talisman") {
				cd *= 0.80
			}
			if r.FeverLeft > 0 {
				cd *= 0.80
				dmg *= 1.20
			}

			ax, ay := p.Input.AimX, p.Input.AimY
			if math.Hypot(ax, ay) < 0.1 && p.AutoAim {
				if tx, ty, ok := r.findAutoAimVectorLocked(p.X, p.Y); ok {
					ax, ay = tx, ty
				}
			}
			if math.Hypot(ax, ay) < 0.1 {
				ax, ay = p.FacingX, p.FacingY
			}
			if math.Hypot(ax, ay) < 0.1 {
				ax, ay = 0, 1
			}
			an := math.Hypot(ax, ay)
			p.FacingX, p.FacingY = ax/an, ay/an
			baseAngle := math.Atan2(p.FacingY, p.FacingX)

			pellets := w.Pellets + synExtraPellets
			if hasRelic(p.Relics, "twin_coin") {
				pellets++
			}
			for i := 0; i < pellets; i++ {
				r.NextSeqID++
				offset := 0.0
				if pellets > 1 {
					spread := math.Max(w.Spread, 0.10)
					offset = (float64(i)/float64(pellets-1) - 0.5) * spread
				}
				ang := baseAngle + offset
				r.Bullets = append(r.Bullets, &BulletEntity{
					ID:        fmt.Sprintf("bp_%d", r.NextSeqID),
					OwnerType: "player",
					OwnerID:   p.AccountID,
					Element:   w.Element,
					X:         p.X,
					Y:         p.Y,
					VX:        math.Cos(ang) * w.Speed,
					VY:        math.Sin(ang) * w.Speed,
					Damage:    dmg,
					TTL:       1.8,
				})
			}
			p.FireCooldown = cd
		}
	}
}

func (r *Room) findAutoAimVectorLocked(px, py float64) (float64, float64, bool) {
	var best *EnemyEntity
	bestScore := 1e9
	for _, e := range r.Enemies {
		if e.HP <= 0 {
			continue
		}
		d := math.Hypot(e.X-px, e.Y-py)
		score := d
		if e.Brain.ExposedLeft > 0 {
			score -= 3.0 // Prioritize exposed enemies for juicy counter-crits!
		}
		if score < bestScore {
			bestScore = score
			best = e
		}
	}
	if best == nil {
		return 0, 0, false
	}
	return best.X - px, best.Y - py, true
}

func (r *Room) stepEnemiesLocked(dt float64) {
	playerSnaps := r.buildPlayerAISnapsLocked()
	var covers []ai.CoverSnapshot
	var hazards []ai.HazardSnapshot
	for _, prop := range r.Props {
		if !prop.Active {
			continue
		}
		if prop.Kind == "pillar" {
			covers = append(covers, ai.CoverSnapshot{X: prop.X, Y: prop.Y, Radius: prop.Radius})
		} else if prop.Kind == "hazard_zone" {
			hazards = append(hazards, ai.HazardSnapshot{X: prop.X, Y: prop.Y, Radius: prop.Radius})
		}
	}

	for _, e := range r.Enemies {
		if e.ElementMarkLeft > 0 {
			e.ElementMarkLeft -= dt
			if e.ElementMarkLeft <= 0 {
				e.ElementMark = ""
				e.ElementOwnerID = ""
			}
		}

		// Boss phase transitions & bullet-hell patterns
		if e.IsBoss {
			r.stepBossPatternsLocked(e, dt, playerSnaps)
		}

		dec := ai.StepFastBrain(&e.Brain, ai.FastBrainInput{
			EnemyX:         e.X,
			EnemyY:         e.Y,
			BaseSpeed:      e.BaseSpeed,
			FeintFrequency: r.Template.FeintFrequency,
			Personality:    r.Template.Personality,
			MacroDirective: r.MacroPlan.Directive,
			MacroFocusID:   r.MacroPlan.FocusTargetID,
			Players:        playerSnaps,
			Covers:         covers,
			Hazards:        hazards,
			DT:             dt,
		}, r.RNG)

		e.X = clampRange(e.X+dec.MoveVX*dt, -ArenaHalfW+1.2, ArenaHalfW-1.2)
		e.Y = clampRange(e.Y+dec.MoveVY*dt, -ArenaHalfH+1.2, ArenaHalfH-1.2)
		if dec.ShouldFire {
			switch e.Archetype {
			case "shotgun_bronze":
				// 5-pellet bronze coin shotgun fan (EtG Shotgun Kin)
				for k := -2; k <= 2; k++ {
					r.NextSeqID++
					ang := dec.AimAngle + float64(k)*0.16
					r.Bullets = append(r.Bullets, &BulletEntity{
						ID: fmt.Sprintf("be_%d", r.NextSeqID), OwnerType: "enemy", OwnerID: e.ID, Element: "metal",
						X: e.X, Y: e.Y, VX: math.Cos(ang) * (dec.BulletSpd * 0.90), VY: math.Sin(ang) * (dec.BulletSpd * 0.90),
						Damage: 12, TTL: 2.2,
					})
				}
			case "talisman_mage":
				// 3-way Bagua talisman fan (EtG Gun Cultist / Mage)
				for k := -1; k <= 1; k++ {
					r.NextSeqID++
					ang := dec.AimAngle + float64(k)*0.22
					r.Bullets = append(r.Bullets, &BulletEntity{
						ID: fmt.Sprintf("be_%d", r.NextSeqID), OwnerType: "enemy", OwnerID: e.ID, Element: "thunder",
						X: e.X, Y: e.Y, VX: math.Cos(ang) * (dec.BulletSpd * 0.95), VY: math.Sin(ang) * (dec.BulletSpd * 0.95),
						Damage: 13, TTL: 2.5,
					})
				}
			default:
				r.NextSeqID++
				r.Bullets = append(r.Bullets, &BulletEntity{
					ID:        fmt.Sprintf("be_%d", r.NextSeqID),
					OwnerType: "enemy",
					OwnerID:   e.ID,
					Element:   "fire",
					X:         e.X,
					Y:         e.Y,
					VX:        math.Cos(dec.AimAngle) * dec.BulletSpd,
					VY:        math.Sin(dec.AimAngle) * dec.BulletSpd,
					Damage:    15,
					TTL:       2.4,
				})
			}
		}
	}
}

func (r *Room) stepBossPatternsLocked(boss *EnemyEntity, dt float64, players []ai.PlayerSnapshot) {
	hpRatio := boss.HP / math.Max(1, boss.MaxHP)
	newPhase := 1
	if hpRatio <= 0.30 {
		newPhase = 3
	} else if hpRatio <= 0.65 {
		newPhase = 2
	}
	if newPhase > boss.BossPhase {
		boss.BossPhase = newPhase
		if newPhase == 2 {
			r.emitEventLocked("boss_phase", boss.X, boss.Y, "二阶段：爆竹螺旋阵！", 2)
			// Summon 2 lantern guards in Phase 2
			for i := 0; i < 2; i++ {
				r.NextSeqID++
				r.Enemies = append(r.Enemies, &EnemyEntity{
					ID: fmt.Sprintf("e_summon_%d", r.NextSeqID), Archetype: "lantern_guard", Name: "护法红灯",
					X: -5.0 + float64(i)*10.0, Y: 5.5, HP: 75 * r.Template.EnemyHPScale, MaxHP: 75 * r.Template.EnemyHPScale, BaseSpeed: 3.8,
				})
			}
		} else if newPhase == 3 {
			r.emitEventLocked("boss_phase", boss.X, boss.Y, "三阶段狂暴：金元宝天降！", 3)
		}
	}

	boss.BossPatternCD -= dt
	boss.BossSpiralAngle += dt * 1.4
	if boss.BossPatternCD > 0 || boss.Brain.ExposedLeft > 0 {
		return
	}

	switch boss.BossPhase {
	case 1:
		// 10-way rotating Lantern Ring
		for i := 0; i < 10; i++ {
			r.NextSeqID++
			ang := boss.BossSpiralAngle + float64(i)*(2*math.Pi/10.0)
			r.Bullets = append(r.Bullets, &BulletEntity{
				ID: fmt.Sprintf("bb_%d", r.NextSeqID), OwnerType: "enemy", OwnerID: boss.ID, Element: "fire",
				X: boss.X, Y: boss.Y, VX: math.Cos(ang) * 8.2, VY: math.Sin(ang) * 8.2, Damage: 14, TTL: 3.0,
			})
		}
		boss.BossPatternCD = 2.6
	case 2:
		// Dual-spiral firecracker barrage + occasional feint opening
		for i := 0; i < 12; i++ {
			r.NextSeqID++
			ang := boss.BossSpiralAngle*1.5 + float64(i)*(2*math.Pi/12.0)
			r.Bullets = append(r.Bullets, &BulletEntity{
				ID: fmt.Sprintf("bb_%d", r.NextSeqID), OwnerType: "enemy", OwnerID: boss.ID, Element: "metal",
				X: boss.X, Y: boss.Y, VX: math.Cos(ang) * 9.0, VY: math.Sin(ang) * 9.0, Damage: 15, TTL: 2.8,
			})
		}
		boss.BossPatternCD = 2.1
	default:
		// Phase 3: Cross barrage + Gold Ingot hazard zone under a live player
		for i := 0; i < 14; i++ {
			r.NextSeqID++
			ang := boss.BossSpiralAngle*2.0 + float64(i)*(2*math.Pi/14.0)
			r.Bullets = append(r.Bullets, &BulletEntity{
				ID: fmt.Sprintf("bb_%d", r.NextSeqID), OwnerType: "enemy", OwnerID: boss.ID, Element: "thunder",
				X: boss.X, Y: boss.Y, VX: math.Cos(ang) * 9.6, VY: math.Sin(ang) * 9.6, Damage: 16, TTL: 2.8,
			})
		}
		for _, p := range players {
			if !p.Downed {
				r.NextSeqID++
				r.Props = append(r.Props, &PropEntity{
					ID: fmt.Sprintf("ingot_haz_%d", r.NextSeqID), Kind: "hazard_zone",
					X: p.X, Y: p.Y, Radius: 2.2, Active: true, TTL: 2.6, Damage: 10,
				})
				break
			}
		}
		boss.BossPatternCD = 1.9
	}
}

func (r *Room) stepBulletsLocked(dt float64) {
	kept := r.Bullets[:0]
	for _, b := range r.Bullets {
		b.X += b.VX * dt
		b.Y += b.VY * dt
		b.TTL -= dt
		if b.TTL <= 0 || math.Abs(b.X) > ArenaHalfW || math.Abs(b.Y) > ArenaHalfH {
			continue
		}

		hitProp := false
		for _, prop := range r.Props {
			if !prop.Active {
				continue
			}
			if prop.Kind == "pillar" && math.Hypot(b.X-prop.X, b.Y-prop.Y) < prop.Radius {
				hitProp = true
				break
			}
			if prop.Kind == "table_flipped" && b.OwnerType == "enemy" && math.Hypot(b.X-prop.X, b.Y-prop.Y) < prop.Radius+0.25 {
				prop.HP -= b.Damage
				if prop.HP <= 0 {
					prop.HP = 0
					prop.Active = false
					r.emitEventLocked("table_flip", prop.X, prop.Y, "红木供桌盾已碎裂！", 0)
				}
				hitProp = true
				break
			}
			if prop.Kind == "firecracker_barrel" && math.Hypot(b.X-prop.X, b.Y-prop.Y) < prop.Radius {
				prop.Active = false
				hitProp = true
				r.detonateFirecrackerBarrelLocked(prop.X, prop.Y, b.OwnerID)
				break
			}
		}
		if hitProp {
			continue
		}

		if b.OwnerType == "player" {
			hit := false
			for _, e := range r.Enemies {
				if e.HP <= 0 {
					continue
				}
				hitRadius := 0.95
				if e.IsBoss {
					hitRadius = 1.65
				}
				if math.Hypot(b.X-e.X, b.Y-e.Y) < hitRadius {
					dmg := b.Damage
					if e.Brain.ExposedLeft > 0 {
						dmg *= ai.ExposedCritBonusMult
						r.emitEventLocked("crit", e.X, e.Y, "破绽反击 +35%！", int(math.Round(dmg)))
					}
					// Cross-player elemental weapon synergy
					if e.ElementMark != "" && e.ElementMark != b.Element && e.ElementOwnerID != b.OwnerID {
						synBonus := 28.0
						if shooter := r.findPlayerLocked(b.OwnerID); shooter != nil {
							if hasRelic(shooter.Relics, "synergy_amp") {
								synBonus *= 1.45
							}
							shooter.Synergies++
						}
						dmg += synBonus
						r.SynergyCount++
						r.emitEventLocked("synergy", e.X, e.Y, synergyName(e.ElementMark, b.Element), int(math.Round(synBonus)))
						// Small AoE splash on elemental synergy
						for _, other := range r.Enemies {
							if other.ID != e.ID && other.HP > 0 && math.Hypot(other.X-e.X, other.Y-e.Y) <= 3.0 {
								other.HP -= synBonus * 0.5
								if other.HP <= 0 {
									r.onEnemyKilledLocked(b.OwnerID)
								}
							}
						}
						e.ElementMark = ""
						e.ElementOwnerID = ""
						e.ElementMarkLeft = 0
					} else {
						e.ElementMark = b.Element
						e.ElementOwnerID = b.OwnerID
						e.ElementMarkLeft = 4.0
					}
					e.HP -= dmg
					if shooter := r.findPlayerLocked(b.OwnerID); shooter != nil {
						w := WeaponCatalog[shooter.WeaponIdx%len(WeaponCatalog)]
						if _, _, _, healOnHit := activeWeaponSynergy(w.ID, shooter.Relics); healOnHit > 0 && !shooter.Downed {
							shooter.HP = math.Min(shooter.MaxHP, shooter.HP+healOnHit)
						}
					}
					if e.HP <= 0 {
						r.onEnemyKilledEntityLocked(e, b.OwnerID)
					}
					hit = true
					break
				}
			}
			if !hit {
				kept = append(kept, b)
			}
		} else {
			hit := false
			for _, p := range r.Players {
				if p.Downed || p.IFrameLeft > 0 {
					continue
				}
				if math.Hypot(b.X-p.X, b.Y-p.Y) < 0.72 {
					r.damagePlayerLocked(p, b.Damage)
					hit = true
					break
				}
			}
			if !hit {
				kept = append(kept, b)
			}
		}
	}
	r.Bullets = kept

	aliveEnemies := r.Enemies[:0]
	for _, e := range r.Enemies {
		if e.HP > 0 {
			aliveEnemies = append(aliveEnemies, e)
		}
	}
	r.Enemies = aliveEnemies
}

func (r *Room) damagePlayerLocked(p *PlayerEntity, dmg float64) {
	if p.Shield > 0 {
		absorb := math.Min(p.Shield, dmg)
		p.Shield -= absorb
		dmg -= absorb
	}
	if dmg <= 0 {
		return
	}
	p.HP -= dmg
	if p.HP <= 0 {
		p.HP = 0
		p.Downed = true
		p.RescuingID = ""
	}
}

func (r *Room) detonateFirecrackerBarrelLocked(x, y float64, triggerAccountID string) {
	r.emitEventLocked("barrel", x, y, "爆竹桶引爆！", 60)
	for _, e := range r.Enemies {
		if e.HP > 0 && math.Hypot(e.X-x, e.Y-y) <= 4.4 {
			e.HP -= 60.0
			if e.HP <= 0 {
				r.onEnemyKilledLocked(triggerAccountID)
			}
		}
	}
	r.NextSeqID++
	r.Props = append(r.Props, &PropEntity{
		ID: fmt.Sprintf("hazard_%d", r.NextSeqID), Kind: "hazard_zone",
		X: x, Y: y, Radius: 3.0, Active: true, TTL: 4.0,
	})
}

func (r *Room) onEnemyKilledEntityLocked(e *EnemyEntity, killerID string) {
	r.onEnemyKilledLocked(killerID)
	if e == nil {
		return
	}
	// Golden Ingot Slime splits into 2 mini imps once on death (EtG Blobulon)
	if e.CanSplit {
		e.CanSplit = false
		for i := 0; i < 2; i++ {
			r.NextSeqID++
			r.Enemies = append(r.Enemies, &EnemyEntity{
				ID:        fmt.Sprintf("e_split_%d", r.NextSeqID),
				Archetype: "slime_ingot",
				Name:      "迷你元宝怪",
				CanSplit:  false,
				X:         clampRange(e.X+float64(i*2-1)*1.1, -ArenaHalfW+1.2, ArenaHalfW-1.2),
				Y:         clampRange(e.Y, -ArenaHalfH+1.2, ArenaHalfH-1.2),
				HP:        36.0 * r.Template.EnemyHPScale,
				MaxHP:     36.0 * r.Template.EnemyHPScale,
				BaseSpeed: 4.3 * r.Template.EnemySpeedScale,
			})
		}
		r.emitEventLocked("crit", e.X, e.Y, "元宝怪分裂！", 2)
		return
	}
	// Drop EtG floor pickups (guaranteed on Boss/Elite, 28% on regular enemies)
	dropChance := 0.28
	if e.IsBoss || e.Archetype == "wealth_guardian_elite" {
		dropChance = 1.0
	}
	if r.RNG.Float64() <= dropChance {
		pool := []string{"pickup_heart", "pickup_armor", "pickup_key", "pickup_blank", "pickup_upgrade"}
		kind := pool[r.RNG.Intn(len(pool))]
		if e.IsBoss {
			kind = "pickup_upgrade"
		}
		r.NextSeqID++
		r.Props = append(r.Props, &PropEntity{
			ID:     fmt.Sprintf("drop_%d", r.NextSeqID),
			Kind:   kind,
			X:      e.X,
			Y:      e.Y,
			Radius: 0.75,
			Active: true,
		})
	}
}

func (r *Room) onEnemyKilledLocked(killerID string) {
	if p := r.findPlayerLocked(killerID); p != nil {
		p.Kills++
		coinGain := 15
		if r.FeverLeft > 0 {
			coinGain = 24
		}
		if p.CoinMult > 0 {
			coinGain = int(math.Round(float64(coinGain) * p.CoinMult))
		}
		p.Coins += coinGain
		if hasRelic(p.Relics, "vamp_ingot") && !p.Downed {
			p.HP = math.Min(p.MaxHP, p.HP+4)
		}
	}
	r.FeverCombo++
	r.FeverDecayLeft = FeverComboDecaySec
	if r.FeverLeft <= 0 && r.FeverCombo >= FeverThresholdKills {
		r.FeverLeft = FeverDurationSec
		r.emitEventLocked("fever", 0, 0, "全队连斩 FEVER！射速与伤害暴涨！", r.FeverCombo)
	}
}

func (r *Room) maybeRequestSlowBrainLocked(now time.Time) {
	if r.SlowBrain == nil || r.MacroInFlight {
		return
	}
	if !r.LastMacroReqAt.IsZero() && now.Sub(r.LastMacroReqAt) < 15*time.Second {
		return
	}
	r.MacroInFlight = true
	r.LastMacroReqAt = now
	liveSnap := r.buildLiveBattleSnapLocked()
	enableLLM := r.Template.EnableLLM

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4500*time.Millisecond)
		defer cancel()
		plan := r.SlowBrain.RequestMacroPlan(ctx, liveSnap, enableLLM)

		r.mu.Lock()
		defer r.mu.Unlock()
		r.MacroInFlight = false
		if r.Status != "running" {
			return
		}
		fresh := r.buildLiveBattleSnapLocked()
		if accepted, ok, _ := ai.ValidateAndInterceptMacro(plan, fresh, time.Now()); ok {
			r.MacroPlan = accepted
		}
	}()
}

func (r *Room) buildPlayerAISnapsLocked() []ai.PlayerSnapshot {
	out := make([]ai.PlayerSnapshot, 0, len(r.Players))
	for _, p := range r.Players {
		out = append(out, ai.PlayerSnapshot{
			ID:                     p.AccountID,
			X:                      p.X,
			Y:                      p.Y,
			VX:                     p.VX,
			VY:                     p.VY,
			HP:                     p.HP,
			MaxHP:                  p.MaxHP,
			Downed:                 p.Downed,
			RescuingID:             p.RescuingID,
			Rolling:                p.RollLeft > 0,
			Invulnerable:           p.IFrameLeft > 0,
			PostRollVulnerableLeft: p.PostRollVulnerableLeft,
		})
	}
	return out
}

func (r *Room) buildLiveBattleSnapLocked() ai.LiveBattleSnapshot {
	snaps := r.buildPlayerAISnapsLocked()
	activeRescue := false
	for _, s := range snaps {
		if s.RescuingID != "" {
			activeRescue = true
			break
		}
	}
	return ai.LiveBattleSnapshot{
		Wave:            r.Wave,
		Players:         snaps,
		ActiveRescue:    activeRescue,
		AliveEnemyCount: len(r.Enemies),
		FeverActive:     r.FeverLeft > 0,
	}
}

func (r *Room) allPlayersDownedLocked() bool {
	if len(r.Players) == 0 {
		return false
	}
	for _, p := range r.Players {
		if !p.Downed {
			return false
		}
	}
	return true
}

func (r *Room) finishLocked(result string, now time.Time) {
	r.Status = result
	r.Phase = result
	if r.CallbackFn == nil {
		return
	}
	report := protocol.SettlementReport{
		RoomID:         r.ID,
		TemplateCode:   r.Template.Code,
		Result:         result,
		WaveReached:    r.Wave,
		DurationSec:    int(now.Sub(r.StartedAt).Seconds()),
		RewardCapRatio: r.Template.RewardCapRatio,
		Players:        make([]protocol.SettlementPlayer, 0, len(r.Players)),
	}
	for _, p := range r.Players {
		report.Players = append(report.Players, protocol.SettlementPlayer{
			AccountID: p.AccountID,
			Kills:     p.Kills,
			Coins:     int(math.Round(float64(p.Coins) * r.Template.RewardCapRatio)),
			Synergies: p.Synergies,
			Survived:  !p.Downed,
		})
	}
	go r.CallbackFn(report)
}

func (r *Room) currentRoomNameLocked() string {
	idx := r.Wave - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(RoomNames) {
		idx = len(RoomNames) - 1
	}
	return RoomNames[idx]
}

func (r *Room) currentFloorBgKeyLocked() string {
	idx := r.Wave - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(FloorBgKeys) {
		idx = len(FloorBgKeys) - 1
	}
	return FloorBgKeys[idx]
}

func (r *Room) buildSnapshotLocked() protocol.RoomSnapshot {
	snap := protocol.RoomSnapshot{
		Type:             "snapshot",
		RoomID:           r.ID,
		RoomName:         r.currentRoomNameLocked(),
		FloorBgKey:       r.currentFloorBgKeyLocked(),
		TemplateCode:     r.Template.Code,
		Tick:             r.Tick,
		Wave:             r.Wave,
		MaxWaves:         r.MaxWaves,
		Status:           r.Status,
		Phase:            r.Phase,
		PortalOpen:       r.PortalOpen,
		IntermissionLeft: round2(math.Max(0, r.IntermissionLeft)),
		FeverCombo:       r.FeverCombo,
		FeverActive:      r.FeverLeft > 0,
		SynergyCount:     r.SynergyCount,
		MacroDirective:   r.MacroPlan.Directive,
		MacroSource:      r.MacroPlan.Source,
		MacroCallout:     r.MacroPlan.Callout,
		Players:          make([]protocol.PlayerView, 0, len(r.Players)),
		Enemies:          make([]protocol.EnemyView, 0, len(r.Enemies)),
		Bullets:          make([]protocol.BulletView, 0, len(r.Bullets)),
		Props:            make([]protocol.PropView, 0, len(r.Props)),
		ShopOffers:       append([]protocol.ShopOfferView(nil), r.ShopOffers...),
		Events:           append([]protocol.CombatEventView(nil), r.Events...),
	}
	for _, p := range r.Players {
		w := WeaponCatalog[p.WeaponIdx%len(WeaponCatalog)]
		synName, _, _, _ := activeWeaponSynergy(w.ID, p.Relics)
		cdRatio := clampRange(p.RollCooldown/DodgeCooldownSec, 0, 1)
		snap.Players = append(snap.Players, protocol.PlayerView{
			AccountID:         p.AccountID,
			Nickname:          p.Nickname,
			X:                 round2(p.X),
			Y:                 round2(p.Y),
			FacingX:           round2(p.FacingX),
			FacingY:           round2(p.FacingY),
			HP:                round2(p.HP),
			MaxHP:             p.MaxHP,
			Shield:            round2(p.Shield),
			WeaponID:          w.ID,
			WeaponName:        w.Name,
			WeaponTier:        p.WeaponTier,
			Element:           w.Element,
			Rolling:           p.RollLeft > 0,
			Invulnerable:      p.IFrameLeft > 0,
			RollCooldownRatio: round2(cdRatio),
			Downed:            p.Downed,
			RescuingID:        p.RescuingID,
			RescueProgress:    round2(clampRange(p.RescueProgress/RescueDurationSec, 0, 1)),
			Connected:         p.Connected,
			AutoAim:           p.AutoAim,
			HeroID:            p.HeroID,
			SkinID:            p.SkinID,
			PetID:             p.PetID,
			Blanks:            p.Blanks,
			Keys:              p.Keys,
			ActiveSynergy:     synName,
			ShopDiscount:      p.ShopDiscount,
			Relics:            append([]string(nil), p.Relics...),
			Kills:             p.Kills,
			Coins:             p.Coins,
		})
	}
	for _, e := range r.Enemies {
		snap.Enemies = append(snap.Enemies, protocol.EnemyView{
			ID:            e.ID,
			Archetype:     e.Archetype,
			Name:          e.Name,
			IsBoss:        e.IsBoss,
			BossPhase:     e.BossPhase,
			X:             round2(e.X),
			Y:             round2(e.Y),
			HP:            round2(e.HP),
			MaxHP:         e.MaxHP,
			State:         e.Brain.State,
			Exposed:       e.Brain.ExposedLeft > 0,
			ElementMark:   e.ElementMark,
			FocusTargetID: e.Brain.FocusTargetID,
		})
	}
	for _, b := range r.Bullets {
		snap.Bullets = append(snap.Bullets, protocol.BulletView{
			ID:        b.ID,
			OwnerType: b.OwnerType,
			OwnerID:   b.OwnerID,
			Element:   b.Element,
			X:         round2(b.X),
			Y:         round2(b.Y),
			VX:        round2(b.VX),
			VY:        round2(b.VY),
		})
	}
	for _, pr := range r.Props {
		snap.Props = append(snap.Props, protocol.PropView{
			ID:     pr.ID,
			Kind:   pr.Kind,
			X:      pr.X,
			Y:      pr.Y,
			Radius: pr.Radius,
			HP:     round2(pr.HP),
			MaxHP:  pr.MaxHP,
			Active: pr.Active,
		})
	}
	return snap
}

func (r *Room) Snapshot() protocol.RoomSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buildSnapshotLocked()
}

func (r *Room) broadcastSnapshot(snap protocol.RoomSnapshot) {
	raw, err := json.Marshal(snap)
	if err != nil {
		return
	}
	r.mu.Lock()
	conns := make([]*ws.Conn, 0, len(r.Players))
	for _, p := range r.Players {
		if p.Connected && p.Conn != nil {
			conns = append(conns, p.Conn)
		}
	}
	r.mu.Unlock()
	for _, c := range conns {
		_ = c.WriteText(raw)
	}
}

func (r *Room) findPlayerLocked(accountID string) *PlayerEntity {
	for _, p := range r.Players {
		if p.AccountID == accountID {
			return p
		}
	}
	return nil
}

func SendSettlementWebhook(url, secret string, report protocol.SettlementReport) error {
	if url == "" {
		return nil
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	req.Header.Set("X-Battle-Signature", hex.EncodeToString(mac.Sum(nil)))
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("settlement callback status %d", resp.StatusCode)
	}
	return nil
}

func synergyName(e1, e2 string) string {
	pair := e1 + "+" + e2
	switch pair {
	case "fire+thunder", "thunder+fire":
		return "雷火震爆！"
	case "fire+metal", "metal+fire":
		return "熔金溅射！"
	case "jade+thunder", "thunder+jade":
		return "灵木感电！"
	default:
		return "五行元素连携！"
	}
}

func hasRelic(list []string, id string) bool {
	for _, v := range list {
		if v == id {
			return true
		}
	}
	return false
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func clampUnit(v float64) float64 {
	return clampRange(v, -1, 1)
}

func clampRange(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
