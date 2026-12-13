package i18n

var es = map[string]string{
	"config.syntax":              "línea %s: %s",
	"config.invalid":             "%s",
	"config.unknown_setting":     "ajuste desconocido: %s",
	"config.bad_memory":          "%s debe ser un tamaño como 512M o 6G",
	"config.bad_choice":          "%s debe ser uno de: %s",
	"config.bad_window":          "%s debe ser un intervalo de horas como 04:00-06:00",
	"config.bad_duration":        "%s debe ser una duración como 30s, 5m o 24h",
	"config.bad_number":          "%s debe ser un número entero de al menos %s",
	"config.last_valid_unsaved":  "los ajustes se aplican, pero no se pudo guardar la copia para el próximo arranque en %s: %s",
	"config.unreadable":          "no se puede leer el fichero de configuración: %s",
	"config.bad_path":            "%s debe ser una ruta absoluta",
	"config.inline_table":        "%s es una tabla en línea; edita el fichero a mano para cambiarla",
	"config.not_applied":         "la edición no cambió %s",
	"config.last_valid_unusable": "la copia guardada de los últimos ajustes válidos en %s no sirve (%s); se usan los valores por defecto",
}
