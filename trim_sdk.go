package main

import (
	_ "embed"
)

// @trimjs/web-app 0.7.0 (MIT), bundled for offline use by the fnOS host page.
//
//go:embed assets/trim-web-app.js
var trimWebAppSDK []byte
