package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	// shared
	PostgresURL      string
	PostgresMaxConns int // this process's pool size - see db.Connect
	RedisAddr        string
	KafkaBrokers   []string
	KafkaTopic     string
	JWTSecret      string

	// api-server
	HTTPAddr        string
	BidRateLimitPerSec int
	CORSOrigin      string
	// Item photos (S3-compatible store, MinIO here). Uploads are off when
	// S3Endpoint is empty.
	S3Endpoint  string
	S3AccessKey string
	S3SecretKey string
	S3Bucket    string

	// bid-worker
	KafkaGroupID       string
	AntiSnipeWindow    time.Duration
	AntiSnipeExtension time.Duration
	BatchSize          int
	BatchInterval      time.Duration
	TickInterval       time.Duration
	// ProbeInterval/StuckAfter: bid-worker's stuck-consumer check (worker/probe.go). ProbeInterval 0 turns it off.
	ProbeInterval time.Duration
	StuckAfter    time.Duration
	MetricsAddr       string // bid-worker's standalone /metrics server (api-server exposes it on HTTPAddr instead)
}

// DefaultJWTSecret is for local development; api-server warns when it's in use.
const DefaultJWTSecret = "dev-secret-change-me"

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func getEnvDuration(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return fallback
}

func splitList(v string) []string {
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func Load() Config {
	return Config{
		PostgresURL:      getEnv("POSTGRES_URL", "postgres://auction:auction@localhost:5432/auction?sslmode=disable"),
		PostgresMaxConns: getEnvInt("POSTGRES_MAX_CONNS", 20),
		RedisAddr:      getEnv("REDIS_ADDR", "localhost:6379"),
		KafkaBrokers:   splitList(getEnv("KAFKA_BROKERS", "localhost:9092")),
		KafkaTopic:     getEnv("KAFKA_TOPIC", "bid-requests"),
		JWTSecret:      getEnv("JWT_SECRET", DefaultJWTSecret),

		HTTPAddr:           getEnv("HTTP_ADDR", ":8080"),
		BidRateLimitPerSec: getEnvInt("BID_RATE_LIMIT_PER_SEC", 10),
		CORSOrigin:         getEnv("CORS_ORIGIN", "http://localhost:8080"),
		S3Endpoint:         getEnv("S3_ENDPOINT", ""),
		S3AccessKey:        getEnv("S3_ACCESS_KEY", ""),
		S3SecretKey:        getEnv("S3_SECRET_KEY", ""),
		S3Bucket:           getEnv("S3_BUCKET", "item-images"),

		KafkaGroupID:       getEnv("KAFKA_GROUP_ID", "bid-worker"),
		AntiSnipeWindow:    getEnvDuration("ANTI_SNIPE_WINDOW", 60*time.Second),
		AntiSnipeExtension: getEnvDuration("ANTI_SNIPE_EXTENSION", 60*time.Second),
		BatchSize:          getEnvInt("BATCH_SIZE", 50),
		BatchInterval:      getEnvDuration("BATCH_INTERVAL", 500*time.Millisecond),
		TickInterval:       getEnvDuration("TICK_INTERVAL", 1*time.Second),
		ProbeInterval:      getEnvDuration("PROBE_INTERVAL", 5*time.Second),
		StuckAfter:         getEnvDuration("STUCK_AFTER", 30*time.Second),
		MetricsAddr:        getEnv("METRICS_ADDR", ":9101"),
	}
}
