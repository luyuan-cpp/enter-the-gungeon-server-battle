package main

import (
	"log"
	"net/http"
	"os"
	"strconv"

	"enter-the-gungeon/server-battle/internal/server"
)

func main() {
	cfg := server.Config{
		Addr:                envOr("BATTLE_WS_ADDR", ":8090"),
		TicketSecret:        envOr("INTERNAL_TICKET_SECRET", "change-me-in-prod"),
		CORSAllowedOrigins:  envOr("DAO_CORS_ALLOWED_ORIGINS", "*"),
		PlatformCallbackURL: os.Getenv("PLATFORM_CALLBACK_URL"),
		ProvidersConfigPath: envOr("FREE_LLM_PROVIDERS_PATH", "../config/free_llm_providers.json"),
		WebClientDir:        envOr("WEB_CLIENT_DIR", "../client/MobileWebPlayable"),
		ArtDir:              envOr("ART_DIR", "../art"),
		RateLimitIPRPS:      envFloat("RATE_LIMIT_IP_RPS", 30),
		RateLimitAccountRPS: envFloat("RATE_LIMIT_ACCOUNT_RPS", 15),
		MaxWSConnsPerIP:     envInt("WS_MAX_CONNS_PER_IP", 8),
		MaxWSMessageBytes:   int64(envInt("WS_MAX_MESSAGE_BYTES", 32768)),
	}
	bs := server.NewBattleServer(cfg)
	log.Printf("[server-battle] listening on %s (providers=%s)", cfg.Addr, cfg.ProvidersConfigPath)
	if err := http.ListenAndServe(cfg.Addr, bs.Handler()); err != nil {
		log.Fatal(err)
	}
}

func envOr(k, fallback string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return fallback
}

func envInt(k string, fallback int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil && v > 0 {
		return v
	}
	return fallback
}

func envFloat(k string, fallback float64) float64 {
	if v, err := strconv.ParseFloat(os.Getenv(k), 64); err == nil && v > 0 {
		return v
	}
	return fallback
}
