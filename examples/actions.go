// Package example demonstrates native lazygram actions with native Go helpers.
package example

import (
	"context"

	llgo "github.com/ll-tg/ll-go"
)

// DemonstrateActions shows the shortest-syntax-inspired Go helpers in a handler.
// The caller supplies a valid message update and destination chat.
func DemonstrateActions(ctx context.Context, bot *llgo.Bot, update llgo.Update, chatID int64) error {
	keyboard := llgo.Keyboard(llgo.Button("Yes", "yes"), llgo.Button("No", "no"))
	return llgo.Actions(
		func() error {
			opts := llgo.Mute()
			opts.ParseMode = llgo.HTML
			opts.ReplyMarkup = keyboard
			return bot.Send(ctx, chatID, "<b>Choose an action</b>", opts)
		},
		func() error {
			return bot.Photo(ctx, chatID, "Example photo", "https://example.com/photo.jpg")
		},
		func() error { return bot.Location(ctx, chatID, 16.8409, 96.1735, llgo.MessageOptions{}) },
		func() error { return bot.Poll(ctx, chatID, "Tea or coffee?", []string{"Tea", "Coffee"}, true) },
		func() error { return bot.ReplyTo(ctx, update, "Reply in the source thread", llgo.MessageOptions{}) },
		func() error { return bot.Forward(ctx, update, 0) },
		func() error { return bot.Copy(ctx, update, chatID) },
	)
}
