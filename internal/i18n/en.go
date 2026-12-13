package i18n

var en = map[string]string{
	"config.syntax":              "line %s: %s",
	"config.invalid":             "%s",
	"config.unknown_setting":     "unknown setting %s",
	"config.bad_memory":          "%s must be a size like 512M or 6G",
	"config.bad_choice":          "%s must be one of: %s",
	"config.bad_window":          "%s must be a time range like 04:00-06:00",
	"config.bad_duration":        "%s must be a duration like 30s, 5m or 24h",
	"config.bad_number":          "%s must be a whole number of at least %s",
	"config.last_valid_unsaved":  "cannot save last valid config to %s: %s",
	"config.unreadable":          "cannot read the config file: %s",
	"config.bad_path":            "%s must be an absolute path",
	"config.inline_table":        "%s is an inline table; edit the file by hand to change it",
	"config.not_applied":         "%s was not changed by the edit",
	"config.last_valid_unusable": "the saved copy of the last valid settings in %s is unusable (%s); using defaults",
}
