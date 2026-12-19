package adminweb

import "github.com/ebrgr/tunetrail/internal/httpx"

// ServerSettingsSections preserves the shared ordered configuration documents.
var ServerSettingsSections = httpx.ServerSettingsSections

// SettingsTab delegates read-route recognition to the HTTP leaf.
func SettingsTab(path string) string { return httpx.SettingsTab(path) }

// SafeReturn preserves the shared redirect allowlist.
func SafeReturn(raw string) string { return httpx.SafeReturn(raw) }

// MediaTaskAllowed keeps task routing and redirect validation aligned.
func MediaTaskAllowed(kind, task string) bool { return httpx.MediaTaskAllowed(kind, task) }

// SafeHistoryReturn keeps a history return within its profile.
func SafeHistoryReturn(raw, slug string) string { return httpx.SafeHistoryReturn(raw, slug) }

// SafeLanguageReturn preserves language-switch redirect validation.
func SafeLanguageReturn(raw string) string { return httpx.SafeLanguageReturn(raw) }
