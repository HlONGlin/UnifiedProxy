package app

import "strings"

// Keep the former palette values readable in backups and API requests.
var uiThemes = map[string]string{
	"light": "light", "dark": "dark",
	"t0": "light", "t1": "light", "t2": "dark", "t3": "light", "t4": "light",
	"shadcn": "light", "md3": "light", "liquid": "light",
}

func normalizeUITheme(theme string) string {
	if normalized := uiThemes[strings.TrimSpace(theme)]; normalized != "" {
		return normalized
	}
	return defaultUITheme
}

func themedPage(page, theme string) string {
	return strings.Replace(page, `data-theme="light"`, `data-theme="`+normalizeUITheme(theme)+`"`, 1)
}

func (a *App) uiTheme() string {
	return normalizeUITheme(a.manager.settingsSnapshot().UITheme)
}

func init() {
	registerServerMessages(map[string][10]string{
		"面板外观主题无效": {"Invalid panel theme", "面板外觀主題無效", "パネルのテーマが無効です", "Неверная тема панели", "پوستهٔ پنل نامعتبر است", "Giao diện bảng điều khiển không hợp lệ", "Tema del panel no válido", "Panel teması geçersiz", "Неправильна тема панелі", "Tema do painel inválido"},
	}, nil)
}
