package main

import _ "embed"

// Lucide Icons subset (ISC License) rendered as CSS mask images so icons
// align exactly with text and buttons without font baseline issues.
//
//go:embed assets/icons.css
var iconFontCSSData string

func iconFontCSS() string {
	return iconFontCSSData
}
