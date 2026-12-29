package web

import "embed"

// StaticFiles holds the embedded single-page dashboard assets.
//
//go:embed static/*
var StaticFiles embed.FS
