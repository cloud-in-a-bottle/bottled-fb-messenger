package messenger

import "github.com/cloud-in-a-bottle/bottled-bridge-core/web"

var Branding = web.Branding{
	Title:       "Bottled Messenger",
	Network:     "Messenger",
	AccentColor: "#0a7cff",
	LoginIntro: "This server logs in to your Facebook account like another browser would, and keeps a copy of your " +
		"chats. Logging in with cookies from a browser where you're already signed in is the most reliable; password " +
		"login uses Messenger's mobile app API and may need a verification code.",
	LoginFlows: []web.LoginFlowLabel{
		{ID: "messenger", Label: "Cookies from messenger.com",
			Hint: "Recommended. Copy your session from a browser where you're logged in to messenger.com."},
		{ID: "facebook", Label: "Cookies from facebook.com", Hint: "The same, from facebook.com."},
		{ID: "messenger-lite-android", Label: "Email or phone and password",
			Hint: "Uses the Messenger Android app's login. You may be asked for a 2FA code or to approve the login."},
		{ID: "messenger-lite", Label: "Email or phone and password (iOS)", Hint: "Uses the Messenger iOS app's login instead."},
	},
	LoginFallbackHint: "Try logging in with cookies instead.",
	HistoryHelp: "Each chat brings its last ~20 messages when it first appears here, and anything missed while this " +
		"server was offline. Older history isn't fetched from Messenger, to keep this server's traffic like a normal " +
		"client's. For end-to-end encrypted chats, import an export (above) to fill in what came before.",
	Extensions: []web.Extension{{Module: "import.js", Events: []string{"import"}}},
}
