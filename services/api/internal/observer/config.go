// Package observer implements the Note AI monitoring observer agent.
package observer

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Config contains observer settings coming from environment variables.
type Config struct {
	APIURL              string
	HealthURL           string
	NginxURL            string
	VMURL               string
	Token               string
	DBPath              string
	VKAPIToken          string
	VKGroupID           string
	VKAdminUserID       string
	VKAPIBase           string
	Timezone            string
	CheckInterval       time.Duration
	AlertWindow         time.Duration
	ErrorRateThreshold  float64
	MinErrors           int
	AlertCooldown       time.Duration
	DefaultIntervalMin  int
	DefaultBudgetUSD    float64
	LLMTimeout          time.Duration
	MonitorTimeout      time.Duration
	HealthTimeout       time.Duration
	HealthFailThreshold int
}

// LoadConfig reads observer configuration from the environment.
func LoadConfig() Config {
	apiURL := envString("OBSERVER_API_URL", "http://127.0.0.1:8080")
	return Config{
		APIURL:              apiURL,
		HealthURL:           envString("OBSERVER_HEALTH_URL", strings.TrimRight(apiURL, "/")+"/healthz"),
		NginxURL:            envString("OBSERVER_NGINX_URL", ""),
		VMURL:               envString("OBSERVER_VM_URL", "http://127.0.0.1:8428"),
		Token:               os.Getenv("OBSERVER_TOKEN"),
		DBPath:              envString("OBSERVER_DB", "observer.db"),
		VKAPIToken:          os.Getenv("VK_GROUP_TOKEN"),
		VKGroupID:           os.Getenv("VK_GROUP_ID"),
		VKAdminUserID:       os.Getenv("VK_ADMIN_USER_ID"),
		VKAPIBase:           envString("VK_API_BASE", "https://api.vk.com/method"),
		Timezone:            envString("OBSERVER_TZ", "Europe/Moscow"),
		CheckInterval:       time.Duration(envInt("OBSERVER_CHECK_INTERVAL_SECONDS", 60)) * time.Second,
		AlertWindow:         time.Duration(envInt("OBSERVER_ALERT_WINDOW_MINUTES", 5)) * time.Minute,
		ErrorRateThreshold:  envFloat("OBSERVER_ERROR_RATE_THRESHOLD", 0.2),
		MinErrors:           envInt("OBSERVER_MIN_ERRORS", 3),
		AlertCooldown:       time.Duration(envInt("OBSERVER_ALERT_COOLDOWN_MINUTES", 30)) * time.Minute,
		DefaultIntervalMin:  envInt("OBSERVER_DEFAULT_INTERVAL_MINUTES", 180),
		DefaultBudgetUSD:    envFloat("OBSERVER_DEFAULT_BUDGET_USD", 1.0),
		LLMTimeout:          time.Duration(envInt("OBSERVER_LLM_TIMEOUT_SECONDS", 90)) * time.Second,
		MonitorTimeout:      10 * time.Second,
		HealthTimeout:       5 * time.Second,
		HealthFailThreshold: envInt("OBSERVER_HEALTH_FAIL_THRESHOLD", 3),
	}
}

func envString(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key)))
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

func envFloat(key string, fallback float64) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv(key)), 64)
	if err != nil || v < 0 {
		return fallback
	}
	return v
}
