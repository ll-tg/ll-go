//go:build llgo_entrypoint

package main

func BuildBot() (*llgo.Bot, error) {
	cfg := llgo.Config{
		Token:         os.Getenv("TELEGRAM_BOT_TOKEN"),
		Listen:        os.Getenv("LLGO_LISTEN"),
		WebhookSecret: os.Getenv("TELEGRAM_WEBHOOK_SECRET"),
		FileRoot:      os.Getenv("LLGO_FILE_ROOT"),
		Mode:          os.Getenv("LLGO_MODE"),
	}
	return llgo.New(cfg, func(ctx context.Context, update llgo.Update, b *llgo.Bot) error {
		if update.Message == nil {
			return nil
		}
		return b.API(ctx, "sendMessage", map[string]any{
			"chat_id": update.Message.Chat.ID,
			"text":    "Hello from Go.",
		}, nil)
	})
}
