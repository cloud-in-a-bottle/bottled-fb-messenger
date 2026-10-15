package messenger

import "github.com/cloud-in-a-bottle/bottled-bridge-core/web"

// Messaging describes Messenger to apps using the messaging service. People's remote IDs are Facebook user IDs.
var Messaging = web.MessagingOptions{Network: "messenger"}
