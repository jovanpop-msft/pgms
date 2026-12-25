package config

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/radix29/gokit/slicex"
)

// Every option the Options and Profile dialogs list has its own label, in a
// fixed order, and the zero value is the first: a saved 0 means the default.
func TestOptionListsAndLabels(t *testing.T) {
	icons := AllIconStyles()
	if icons[0] != IconStyle(0) {
		t.Errorf("first icon style %v, want the zero value", icons[0])
	}
	iconLabels := slicex.Map(icons, IconStyleName)
	if want := []string{"Emoji", "Symbols", "Portable", "None"}; !slices.Equal(iconLabels, want) {
		t.Errorf("icon style labels = %q, want %q", iconLabels, want)
	}

	themes := AllColorThemes()
	if themes[0] != ColorTheme(0) {
		t.Errorf("first theme %v, want the zero value", themes[0])
	}
	themeLabels := slicex.Map(themes, ColorThemeName)
	if want := []string{"Dark", "Light", "Classic", "Midnight", "Midnight Blue", "Norton"}; !slices.Equal(themeLabels, want) {
		t.Errorf("theme labels = %q, want %q", themeLabels, want)
	}

	seen := map[string]bool{}
	for _, a := range AllAllowClasses() {
		label := AllowClassLabel(a)
		if label == string(a) || seen[label] {
			t.Errorf("AllowClassLabel(%q) = %q: not a label of its own", a, label)
		}
		seen[label] = true
	}
	if got := AllowClassLabel("custom"); got != "custom" {
		t.Errorf("an unknown class is labelled %q, want it spelled as stored", got)
	}
}

// ConfigDir names the directory holding config.json and the key, under pgms's
// own folder.
func TestConfigDir(t *testing.T) {
	dir := scratchConfigDir(t)
	if got := ConfigDir(); got != dir || filepath.Base(got) != "pgms" {
		t.Errorf("ConfigDir() = %q, want %q (a pgms folder)", got, dir)
	}
}
