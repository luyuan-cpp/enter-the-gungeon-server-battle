package ai

import (
	"math"
	"math/rand"
)

// FastBrainConfig tunes the 20Hz Utility AI + Micro-FSM humanlike PVE parameters.
const (
	TargetInertiaSec     = 1.8
	HazardReactionSec    = 0.40
	AimLeadJitterMaxDeg  = 7.0
	FeintExposedDurSec   = 1.20
	ExposedCritBonusMult = 1.35 // +35% counter-crit damage during exposed window
)

type PlayerSnapshot struct {
	ID                     string
	X, Y                   float64
	VX, VY                 float64
	HP, MaxHP              float64
	Downed                 bool
	RescuingID             string
	Rolling                bool
	Invulnerable           bool
	PostRollVulnerableLeft float64
}

type CoverSnapshot struct {
	X, Y   float64
	Radius float64
}

type HazardSnapshot struct {
	X, Y   float64
	Radius float64
}

type EnemyBrainState struct {
	State             string
	FocusTargetID     string
	FocusLockLeft     float64
	HazardSawTime     float64
	HazardEvadeVecX   float64
	HazardEvadeVecY   float64
	FeintCooldown     float64
	FeintDashLeft     float64
	ExposedLeft       float64
	FireCooldown      float64
	FlankSign         float64 // +1 or -1 arc orbit direction
}

type FastBrainInput struct {
	EnemyX, EnemyY float64
	BaseSpeed      float64
	FeintFrequency float64
	Personality    string
	MacroDirective string // "DEFAULT" | "HUNT_RESCUER" | "ALL_IN_BURST" | "FLANK_PRESSURE" | "COVER_REGROUP"
	MacroFocusID   string
	Players        []PlayerSnapshot
	Covers         []CoverSnapshot
	Hazards        []HazardSnapshot
	DT             float64
}

type FastBrainDecision struct {
	MoveVX    float64
	MoveVY    float64
	ShouldFire bool
	AimAngle  float64
	BulletSpd float64
	State     string
	Exposed   bool
	FocusID   string
}

func StepFastBrain(b *EnemyBrainState, in FastBrainInput, rng *rand.Rand) FastBrainDecision {
	if b.FlankSign == 0 {
		if rng.Intn(2) == 0 {
			b.FlankSign = 1
		} else {
			b.FlankSign = -1
		}
	}
	if b.FocusLockLeft > 0 {
		b.FocusLockLeft -= in.DT
	}
	if b.FeintCooldown > 0 {
		b.FeintCooldown -= in.DT
	}
	if b.FireCooldown > 0 {
		b.FireCooldown -= in.DT
	}

	// 1) Exposed recovery state after a feint dash: 1.2s vulnerable window (+35% crit taken).
	if b.ExposedLeft > 0 {
		b.ExposedLeft -= in.DT
		if b.ExposedLeft < 0 {
			b.ExposedLeft = 0
		}
		b.State = "EXPOSED_VULNERABLE"
		return FastBrainDecision{
			State:   b.State,
			Exposed: b.ExposedLeft > 0,
			FocusID: b.FocusTargetID,
		}
	}

	// 2) Active feint dash transition into exposed state.
	if b.FeintDashLeft > 0 {
		b.FeintDashLeft -= in.DT
		target := findPlayer(in.Players, b.FocusTargetID)
		vx, vy := 0.0, 0.0
		if target != nil {
			dx, dy := target.X-in.EnemyX, target.Y-in.EnemyY
			dist := math.Hypot(dx, dy)
			if dist > 0.01 {
				vx = (dx / dist) * in.BaseSpeed * 1.85
				vy = (dy / dist) * in.BaseSpeed * 1.85
			}
		}
		if b.FeintDashLeft <= 0 {
			b.FeintDashLeft = 0
			b.ExposedLeft = FeintExposedDurSec
			b.State = "EXPOSED_VULNERABLE"
			return FastBrainDecision{State: b.State, Exposed: true, FocusID: b.FocusTargetID}
		}
		b.State = "FEINT_DASH"
		return FastBrainDecision{MoveVX: vx, MoveVY: vy, State: b.State, FocusID: b.FocusTargetID}
	}

	// 3) Hazard stepping reaction with 0.40s humanlike delay.
	inHazard, evadeX, evadeY := detectHazard(in.EnemyX, in.EnemyY, in.Hazards)
	if inHazard {
		b.HazardSawTime += in.DT
		b.HazardEvadeVecX, b.HazardEvadeVecY = evadeX, evadeY
		if b.HazardSawTime >= HazardReactionSec {
			b.State = "EVADE_HAZARD"
			return FastBrainDecision{
				MoveVX:  b.HazardEvadeVecX * in.BaseSpeed * 1.2,
				MoveVY:  b.HazardEvadeVecY * in.BaseSpeed * 1.2,
				State:   b.State,
				FocusID: b.FocusTargetID,
			}
		}
	} else {
		b.HazardSawTime = 0
	}

	// 4) Utility target selection with inertia + rescue/post-roll interrupts.
	target, state := selectTargetAndState(b, in)
	if target == nil {
		b.State = "IDLE"
		return FastBrainDecision{State: b.State}
	}
	b.State = state

	dx := target.X - in.EnemyX
	dy := target.Y - in.EnemyY
	dist := math.Hypot(dx, dy)
	if dist < 0.001 {
		dist = 0.001
	}
	dirX, dirY := dx/dist, dy/dist

	// Trigger feint dash at mid-range when cooled down.
	if b.FeintCooldown <= 0 && dist > 3.0 && dist < 8.5 && in.FeintFrequency > 0 {
		chancePerTick := in.FeintFrequency * 0.45 * in.DT
		if in.Personality == "trickster" {
			chancePerTick *= 1.5
		}
		if rng.Float64() < chancePerTick {
			b.FeintDashLeft = 0.35
			b.FeintCooldown = 5.5
			b.State = "FEINT_DASH"
			return FastBrainDecision{
				MoveVX:  dirX * in.BaseSpeed * 1.85,
				MoveVY:  dirY * in.BaseSpeed * 1.85,
				State:   b.State,
				FocusID: b.FocusTargetID,
			}
		}
	}

	// Movement vector by Micro-FSM state: arc flank, cover kiting, or pressure.
	var moveX, moveY float64
	switch b.State {
	case "DISRUPT_RESCUE", "PUNISH_POST_ROLL":
		// Close distance decisively to punish recovery or interrupt rescue.
		moveX = dirX * in.BaseSpeed * 1.1
		moveY = dirY * in.BaseSpeed * 1.1
	case "KITE_COVER":
		cx, cy, hasCover := nearestCoverOffset(in.EnemyX, in.EnemyY, target.X, target.Y, in.Covers)
		if hasCover {
			moveX = cx * in.BaseSpeed
			moveY = cy * in.BaseSpeed
		} else {
			// Kite backward while strafing.
			moveX = (-dirX*0.6 + -dirY*b.FlankSign*0.8) * in.BaseSpeed
			moveY = (-dirY*0.6 + dirX*b.FlankSign*0.8) * in.BaseSpeed
		}
	default: // FLANK_ARC
		radial := 0.0
		if dist > 7.0 {
			radial = 0.55
		} else if dist < 4.0 {
			radial = -0.45
		}
		tanX := -dirY * b.FlankSign
		tanY := dirX * b.FlankSign
		vx := dirX*radial + tanX*0.85
		vy := dirY*radial + tanY*0.85
		norm := math.Hypot(vx, vy)
		if norm > 0.001 {
			moveX = (vx / norm) * in.BaseSpeed
			moveY = (vy / norm) * in.BaseSpeed
		}
	}

	// Firing with velocity lead prediction + bounded ±7° humanlike aim jitter.
	shouldFire := false
	aimAngle := math.Atan2(dy, dx)
	bulletSpd := 11.5
	fireInterval := 0.95
	if b.State == "PUNISH_POST_ROLL" || b.State == "DISRUPT_RESCUE" || in.MacroDirective == "ALL_IN_BURST" {
		fireInterval = 0.55
	}
	if b.FireCooldown <= 0 && !target.Invulnerable && dist < 16.0 {
		travelTime := dist / bulletSpd
		leadX := target.X + target.VX*travelTime*0.75
		leadY := target.Y + target.VY*travelTime*0.75
		baseAngle := math.Atan2(leadY-in.EnemyY, leadX-in.EnemyX)
		jitterDeg := (rng.Float64()*2.0 - 1.0) * AimLeadJitterMaxDeg
		aimAngle = baseAngle + jitterDeg*(math.Pi/180.0)
		shouldFire = true
		b.FireCooldown = fireInterval
	}

	return FastBrainDecision{
		MoveVX:     moveX,
		MoveVY:     moveY,
		ShouldFire: shouldFire,
		AimAngle:   aimAngle,
		BulletSpd:  bulletSpd,
		State:      b.State,
		Exposed:    false,
		FocusID:    b.FocusTargetID,
	}
}

func selectTargetAndState(b *EnemyBrainState, in FastBrainInput) (*PlayerSnapshot, string) {
	var best *PlayerSnapshot
	bestScore := -1e9
	bestState := "FLANK_ARC"

	for i := range in.Players {
		p := &in.Players[i]
		if p.Downed || p.HP <= 0 {
			continue
		}
		dist := math.Hypot(p.X-in.EnemyX, p.Y-in.EnemyY)
		score := 100.0 - dist*4.0
		state := "FLANK_ARC"

		// Target selection inertia keeps focus steady unless a tactical interrupt wins decisively.
		if p.ID == b.FocusTargetID && b.FocusLockLeft > 0 {
			score += 24.0
		}
		if p.ID == in.MacroFocusID {
			score += 18.0
		}
		if p.RescuingID != "" {
			score += 55.0
			state = "DISRUPT_RESCUE"
		} else if p.PostRollVulnerableLeft > 0 {
			score += 42.0
			state = "PUNISH_POST_ROLL"
		} else if in.MacroDirective == "COVER_REGROUP" || (in.Personality == "tactical" && dist < 5.0) {
			state = "KITE_COVER"
		}
		if p.MaxHP > 0 && p.HP/p.MaxHP < 0.35 {
			score += 20.0
		}
		if in.MacroDirective == "HUNT_RESCUER" && p.RescuingID != "" {
			score += 30.0
		}

		if score > bestScore {
			bestScore = score
			best = p
			bestState = state
		}
	}

	if best != nil && best.ID != b.FocusTargetID {
		b.FocusTargetID = best.ID
		b.FocusLockLeft = TargetInertiaSec
	}
	return best, bestState
}

func findPlayer(players []PlayerSnapshot, id string) *PlayerSnapshot {
	for i := range players {
		if players[i].ID == id && !players[i].Downed {
			return &players[i]
		}
	}
	return nil
}

func detectHazard(ex, ey float64, hazards []HazardSnapshot) (bool, float64, float64) {
	for _, h := range hazards {
		dx := ex - h.X
		dy := ey - h.Y
		d := math.Hypot(dx, dy)
		if d < h.Radius+0.8 {
			if d < 0.01 {
				return true, 1, 0
			}
			return true, dx / d, dy / d
		}
	}
	return false, 0, 0
}

func nearestCoverOffset(ex, ey, tx, ty float64, covers []CoverSnapshot) (float64, float64, bool) {
	if len(covers) == 0 {
		return 0, 0, false
	}
	bestIdx := -1
	bestDist := 1e9
	for i, c := range covers {
		d := math.Hypot(c.X-ex, c.Y-ey)
		if d < bestDist {
			bestDist = d
			bestIdx = i
		}
	}
	if bestIdx < 0 || bestDist > 10.0 {
		return 0, 0, false
	}
	c := covers[bestIdx]
	// Position on the side of the cover pillar opposite the player.
	awayX := c.X - tx
	awayY := c.Y - ty
	n := math.Hypot(awayX, awayY)
	if n < 0.01 {
		return 0, 0, false
	}
	goalX := c.X + (awayX/n)*(c.Radius+1.1)
	goalY := c.Y + (awayY/n)*(c.Radius+1.1)
	dx, dy := goalX-ex, goalY-ey
	gn := math.Hypot(dx, dy)
	if gn < 0.25 {
		return 0, 0, true
	}
	return dx / gn, dy / gn, true
}
