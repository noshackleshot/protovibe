package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	slugRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)
	screenRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	hexColorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	branchRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

	tagRe      = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	roleRe     = regexp.MustCompile(`^[a-z-]{0,40}$`)
	stateKeyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
)

const branchNameRule = "строчные латинские буквы, цифры, «-» и «_», до 32 символов"

const (
	maxLocatorSel   = 512
	maxLocatorPath  = 1024
	maxTargetText   = 200
	maxStateKeys    = 64
	maxStateString  = 500
	maxViewportSide = 20000
	maxTargetBytes  = 16384
)

func hasControl(s string) bool {
	return strings.ContainsFunc(s, unicode.IsControl)
}

// validateTarget проверяет привязку, присланную слоем пинов. Селектор и путь позже уходят
// в querySelector документа прототипа, а подпись показывается в админке, поэтому всё
// ограничено по длине и алфавиту.
func validateTarget(t *CommentTarget) error {
	l, e := t.Locator, t.Element
	switch {
	case l.V != 1:
		return errors.New("target.locator.v: поддерживается только 1")
	case len(l.Sel) > maxLocatorSel || hasControl(l.Sel):
		return fmt.Errorf("target.locator.sel: не длиннее %d байт, без управляющих символов", maxLocatorSel)
	case len(l.Path) > maxLocatorPath || hasControl(l.Path):
		return fmt.Errorf("target.locator.path: не длиннее %d байт, без управляющих символов", maxLocatorPath)
	case l.Sel == "" && l.Path == "":
		return errors.New("target.locator: нужен sel или path")
	case !tagRe.MatchString(l.Tag):
		return errors.New("target.locator.tag: некорректный тег")
	case utf8.RuneCountInString(l.Text) > maxTargetText || hasControl(l.Text):
		return fmt.Errorf("target.locator.text: не длиннее %d символов, без управляющих", maxTargetText)
	case !(t.FX >= 0 && t.FX <= 1 && t.FY >= 0 && t.FY <= 1):
		return errors.New("target.fx и target.fy должны быть в [0,1]")
	case !tagRe.MatchString(e.Tag):
		return errors.New("target.element.tag: некорректный тег")
	case !roleRe.MatchString(e.Role):
		return errors.New("target.element.role: некорректная роль")
	case utf8.RuneCountInString(e.Text) > maxTargetText || hasControl(e.Text):
		return fmt.Errorf("target.element.text: не длиннее %d символов, без управляющих", maxTargetText)
	case len(t.State) > maxStateKeys:
		return fmt.Errorf("target.state: не больше %d ключей", maxStateKeys)
	}
	for k, v := range t.State {
		if !stateKeyRe.MatchString(k) {
			return fmt.Errorf("target.state: некорректный ключ %q", k)
		}
		switch x := v.(type) {
		case bool, float64:
		case string:
			if utf8.RuneCountInString(x) > maxStateString {
				return fmt.Errorf("target.state.%s: строка длиннее %d символов", k, maxStateString)
			}
		default:
			return fmt.Errorf("target.state.%s: допустимы только строки, числа и булевы", k)
		}
	}
	if v := t.Viewport; v != nil && (v.W < 1 || v.H < 1 || v.W > maxViewportSide || v.H > maxViewportSide) {
		return fmt.Errorf("target.viewport: стороны в [1,%d]", maxViewportSide)
	}
	if raw, err := json.Marshal(t); err != nil || len(raw) > maxTargetBytes {
		return fmt.Errorf("target: не больше %d байт", maxTargetBytes)
	}
	return nil
}

func validateManifest(m Manifest) error {
	if strings.TrimSpace(m.Title) == "" {
		return errors.New("manifest: title обязателен")
	}
	if strings.TrimSpace(m.Project) == "" {
		return errors.New("manifest: project обязателен")
	}
	if !validPlatform(m.Platform) {
		return errors.New("manifest: platform должен быть mobile или web")
	}
	if len(m.Screens) == 0 {
		return errors.New("manifest: screens не может быть пустым")
	}
	seen := make(map[string]bool, len(m.Screens))
	for _, s := range m.Screens {
		if !screenRe.MatchString(s.ID) {
			return fmt.Errorf("manifest: некорректный id экрана %q", s.ID)
		}
		if strings.TrimSpace(s.Title) == "" {
			return fmt.Errorf("manifest: у экрана %q нет title", s.ID)
		}
		if seen[s.ID] {
			return fmt.Errorf("manifest: повторяющийся id экрана %q", s.ID)
		}
		seen[s.ID] = true
	}
	if m.Start == "" || !seen[m.Start] {
		return fmt.Errorf("manifest: start %q не найден среди screens", m.Start)
	}
	if m.ThemeColor != "" && !hexColorRe.MatchString(m.ThemeColor) {
		return errors.New("manifest: theme_color должен быть в формате #rrggbb")
	}
	if m.Branch != "" && !branchRe.MatchString(m.Branch) {
		return errors.New("manifest: branch: " + branchNameRule)
	}
	if m.From != nil && *m.From < 1 {
		return fmt.Errorf("manifest: from: версии v%d нет", *m.From)
	}
	return nil
}
