// Package brand holds the Guildion look the app shares with the addon: the
// coin (tray icon, window icon, the page's banner). See CREDITS.txt.
package brand

import _ "embed"

// CoinPNG is the addon's coin at 128 px.
//
//go:embed coin.png
var CoinPNG []byte
