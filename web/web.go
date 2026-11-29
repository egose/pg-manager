// Package web embeds the server-rendered UI assets.
package web

import "embed"

// Files contains the HTML templates and static assets.
//
//go:embed templates/*.html static/*
var Files embed.FS
