package game

import (
	"testing"
	"time"

	"enter-the-gungeon/server-battle/internal/ai"
	"enter-the-gungeon/server-battle/internal/protocol"
)

func TestDodgeIFramesElementalSynergyExposedCritAndFever(t *testing.T) {
	rm := NewRoom("room_test", protocol.CreateRoomRequest{
		HostAccountID: "p1",
		MaxPlayers:    4,
		Template:      protocol.DefaultTemplate(),
	}, nil, nil)

	p1, err := rm.JoinOrReconnect(protocol.TicketPayload{AccountID: "p1", Nickname: "Dao1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := rm.JoinOrReconnect(protocol.TicketPayload{AccountID: "p2", Nickname: "Dao2"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1) Dodge roll grants i-frames blocking enemy bullet
	p1.X, p1.Y = 0, 0
	rm.ApplyInput("p1", protocol.ClientInput{Type: "input", MoveX: 1, DodgeRoll: true})
	rm.Step(TickDT, time.Now())
	if p1.IFrameLeft <= 0 {
		t.Fatal("expected dodge roll i-frames to activate")
	}
	rm.Bullets = append(rm.Bullets, &BulletEntity{
		ID: "eb1", OwnerType: "enemy", OwnerID: "e1", X: p1.X, Y: p1.Y, Damage: 30, TTL: 1,
	})
	hpBefore := p1.HP
	rm.Step(TickDT, time.Now())
	if p1.HP != hpBefore {
		t.Fatalf("expected i-frames to block damage; before=%.1f after=%.1f", hpBefore, p1.HP)
	}

	// 2) Cross-player elemental synergy + exposed +35% crit
	rm.Enemies = []*EnemyEntity{{
		ID: "e_boss", Archetype: "wealth_guardian_elite", X: 3, Y: 0, HP: 300, MaxHP: 300,
		Brain: ai.EnemyBrainState{ExposedLeft: 1.0},
	}}
	// Player 1 hits with fire -> marks enemy & triggers +35% exposed crit (20 * 1.35 = 27)
	rm.Bullets = []*BulletEntity{
		{ID: "b1", OwnerType: "player", OwnerID: p1.AccountID, Element: "fire", X: 3, Y: 0, Damage: 20, TTL: 1},
	}
	rm.Step(TickDT, time.Now())
	if rm.Enemies[0].HP != 273 {
		t.Fatalf("expected exposed +35%% crit (HP 273), got %.2f", rm.Enemies[0].HP)
	}
	// Player 2 hits with thunder -> triggers cross-player synergy (+28 bonus) + exposed crit
	rm.Bullets = []*BulletEntity{
		{ID: "b2", OwnerType: "player", OwnerID: p2.AccountID, Element: "thunder", X: 3, Y: 0, Damage: 20, TTL: 1},
	}
	rm.Step(TickDT, time.Now())
	if rm.SynergyCount != 1 {
		t.Fatalf("expected 1 cross-player elemental synergy, got %d", rm.SynergyCount)
	}

	// 3) Team Fever activates after 8 kills
	for i := 0; i < FeverThresholdKills; i++ {
		rm.onEnemyKilledLocked(p1.AccountID)
	}
	if rm.FeverLeft <= 0 {
		t.Fatal("expected team Fever to activate after threshold kills")
	}
}

func TestFiveRoomIntermissionSpiritShopAutoAimAndBossPhases(t *testing.T) {
	rm := NewRoom("room_full_loop", protocol.CreateRoomRequest{
		HostAccountID: "p1",
		MaxPlayers:    4,
		Template:      protocol.DefaultTemplate(),
	}, nil, nil)

	p1, err := rm.JoinOrReconnect(protocol.TicketPayload{AccountID: "p1", Nickname: "手游道长"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p1.Coins = 200

	// 1) Auto-aim fires toward enemy even with zero right-stick aim vector (placed clear of barrel_right)
	rm.Enemies = []*EnemyEntity{{ID: "e1", Name: "红灯傀儡", X: 6, Y: -3, HP: 50, MaxHP: 50}}
	p1.X, p1.Y = 0, -3
	rm.ApplyInput("p1", protocol.ClientInput{Type: "input", Fire: true})
	rm.Step(TickDT, time.Now())
	if len(rm.Bullets) == 0 || rm.Bullets[0].VX <= 0 {
		t.Fatalf("expected mobile auto-aim to fire toward +X enemy, got bullets=%+v", rm.Bullets)
	}

	// 2) Clear Room 1 -> enters intermission with open Spirit Shop & Portal
	rm.Enemies = nil
	snap := rm.Step(TickDT, time.Now())
	if snap.Phase != "intermission" || !snap.PortalOpen || len(snap.ShopOffers) < 3 {
		t.Fatalf("expected intermission shop & portal, got phase=%s portal=%v offers=%d", snap.Phase, snap.PortalOpen, len(snap.ShopOffers))
	}

	// Buy weapon upgrade, reroll, seal a relic, and trigger risk-reward Fortune Altar
	rm.ApplyInput("p1", protocol.ClientInput{Type: "shop_buy", ShopItemID: "upgrade_weapon"})
	if p1.WeaponTier != 2 {
		t.Fatalf("expected WeaponTier upgraded to 2, got %d", p1.WeaponTier)
	}
	coinsBeforeAltar := p1.Coins
	hpBeforeAltar := p1.HP
	rm.ApplyInput("p1", protocol.ClientInput{Type: "use_altar"})
	if p1.Coins != coinsBeforeAltar+55 || p1.HP != hpBeforeAltar-25 {
		t.Fatalf("expected Fortune Altar +55 coins / -25 HP, got coins=%d hp=%.1f", p1.Coins, p1.HP)
	}
	suspend, err := rm.ExportSoloSuspendSnapshot("p1")
	if err != nil || suspend["weapon_tier"] != 2 {
		t.Fatalf("expected valid solo suspend snapshot, got %+v err=%v", suspend, err)
	}
	rm.ApplyInput("p1", protocol.ClientInput{Type: "shop_reroll"})
	rm.ApplyInput("p1", protocol.ClientInput{Type: "shop_seal", SealRelicID: "twin_coin"})
	if !hasRelic(p1.SealedRelics, "twin_coin") {
		t.Fatal("expected twin_coin to be sealed")
	}

	// 3) Advance through to Room 5 Boss & verify 3 phases
	rm.spawnWaveLocked(rm.MaxWaves)
	if rm.Phase != "boss" || len(rm.Enemies) != 1 || !rm.Enemies[0].IsBoss {
		t.Fatalf("expected Room 5 Boss encounter, got phase=%s enemies=%d", rm.Phase, len(rm.Enemies))
	}
	boss := rm.Enemies[0]
	boss.HP = boss.MaxHP * 0.50
	rm.Step(TickDT, time.Now())
	if boss.BossPhase != 2 {
		t.Fatalf("expected boss phase 2 at 50%% HP, got %d", boss.BossPhase)
	}
	boss.HP = boss.MaxHP * 0.20
	rm.Step(TickDT, time.Now())
	if boss.BossPhase != 3 {
		t.Fatalf("expected boss phase 3 at 20%% HP, got %d", boss.BossPhase)
	}
}
