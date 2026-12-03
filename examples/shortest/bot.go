package shortest

// This file is shortest-syntax source carried by a valid Go entrypoint. Run it with ll-go as bot.go.
const LLGoShortestSyntax = `/start "Welcome, {text}" HTML mute
/help "Choose an action" [Yes:yes, No:no]
callback_query:yes "You chose yes" alert
inline_query []
text "Echo: {text}"
/photo "A sample photo" https://example.test/photo.jpg
/poll "Tea?" [Yes, No]
/welcome "Welcome" | photo:https://example.test/welcome.jpg "A photo"
`
