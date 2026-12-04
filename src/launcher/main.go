//go:build llgo_entrypoint

package main

func envInt(key string, fallback int) int {
	if value := os.Getenv(key); value != "" {
		if number, err := strconv.Atoi(value); err == nil {
			return number
		}
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	if value := os.Getenv(key); value != "" {
		if parsed, err := strconv.ParseBool(value); err == nil {
			return parsed
		}
	}
	return fallback
}

func envDurationStrict(key string) time.Duration {
	value := os.Getenv(key)
	if value == "" {
		return 0
	}
	duration, err := time.ParseDuration(value)
	if err != nil {
		return -1
	}
	return duration
}

func envIntStrict(key string) int {
	value := os.Getenv(key)
	if value == "" {
		return 0
	}
	number, err := strconv.Atoi(value)
	if err != nil {
		return -1
	}
	return number
}

func BuildBot() (*llgo.Bot, error) {
	cfg := llgo.Config{
		Token:                 os.Getenv("TELEGRAM_BOT_TOKEN"),
		Listen:                os.Getenv("LLGO_LISTEN"),
		WebhookPath:           os.Getenv("LLGO_WEBHOOK_PATH"),
		WebhookSecret:         os.Getenv("TELEGRAM_WEBHOOK_SECRET"),
		FileRoot:              os.Getenv("LLGO_FILE_ROOT"),
		Mode:                  os.Getenv("LLGO_MODE"),
		SpoolPath:             os.Getenv("LLGO_SPOOL_PATH"),
		DeadLetterPath:        os.Getenv("LLGO_DEAD_LETTER_PATH"),
		PollingOffsetPath:     os.Getenv("LLGO_POLLING_OFFSET_PATH"),
		MetricsPath:           os.Getenv("LLGO_METRICS_PATH"),
		TLSCert:               os.Getenv("LLGO_TLS_CERT"),
		TLSKey:                os.Getenv("LLGO_TLS_KEY"),
		TLSCA:                 os.Getenv("LLGO_TLS_CA"),
		Workers:               envInt("LLGO_WORKERS", 9),
		QueueCapacity:         envInt("LLGO_QUEUE_CAPACITY", 1024),
		MaxRetries:            envInt("LLGO_MAX_RETRIES", 5),
		WebhookDedupeCapacity: envIntStrict("LLGO_WEBHOOK_DEDUPE_CAPACITY"),
		WebhookDedupeTTL:      envDurationStrict("LLGO_WEBHOOK_DEDUPE_TTL"),
		Telegram429MaxRetries: envInt("LLGO_TELEGRAM_429_MAX_RETRIES", 3),
		PollingLimit:          envInt("LLGO_POLLING_LIMIT", 100),
		PollingTimeout:        envInt("LLGO_POLLING_TIMEOUT", 25),
		MTLS:                  envBool("LLGO_MTLS", false),
	}
	return llgo.New(cfg, func(ctx context.Context, update llgo.Update, b *llgo.Bot) error {
		if update.Message == nil || update.Message.Text == "" {
			return nil
		}
		reply := fmt.Sprintf("You said: %s", update.Message.Text)
		return b.API(ctx, "sendMessage", map[string]any{"chat_id": update.Message.Chat.ID, "text": reply}, nil)
	})
}
