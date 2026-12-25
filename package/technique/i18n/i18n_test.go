package i18n_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/go-playground/locales"
	"github.com/go-playground/locales/en"
	"github.com/go-playground/locales/vi"

	"github.com/gestgo/gest/package/technique/i18n"
)

func files(en, vi string) fstest.MapFS {
	return fstest.MapFS{"l/en.json": {Data: []byte(en)}, "l/vi.json": {Data: []byte(vi)}}
}

var both = []locales.Translator{en.New(), vi.New()}

func TestTranslate(t *testing.T) {
	s, err := i18n.New(i18n.Config{Dir: "l", Locales: both, Files: files(
		`[{"key":"hi","trans":"Hello {0}"},{"key":"bye","trans":"Bye"},
		  {"key":"days","trans":"{0} day","type":"Cardinal","rule":"One"},{"key":"days","trans":"{0} days","type":"Cardinal","rule":"Other"}]`,
		`[{"key":"hi","trans":"Chào {0}"},{"key":"days","trans":"{0} ngày","type":"Cardinal","rule":"Other"}]`)})
	if err != nil {
		t.Fatal(err)
	}
	for got, want := range map[string]string{
		s.T("vi", "hi", "An"):                    "Chào An",
		s.T("vi", "bye"):                         "Bye",
		s.T("fr", "hi", "An"):                    "Hello An",
		s.T("vi", "nope"):                        "nope",
		s.Cardinal("en", "days", 1, 0, "1"):      "1 day",
		s.Cardinal("en", "days", 2, 0, "2"):      "2 days",
		s.Cardinal("vi", "days", 1, 0, "1"):      "1 ngày",
		s.Locale("fr;q=0.9, vi-VN;q=0.8"):        "vi",
		s.Locale("") + s.Locale("not a header!"): "enen",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestMistakesAreReported(t *testing.T) {
	for want, vi := range map[string]string{
		"unknown plural rule": `[{"key":"d","trans":"{0}","type":"Cardinal","rule":"Some"}]`,
		"unknown type":        `[{"key":"d","trans":"{0}","type":"X","rule":"One"}]`,
		"vi.json":             `{`,
		"onflicting":          `[{"key":"d","trans":"a"},{"key":"d","trans":"b"}]`,
	} {
		if _, err := i18n.New(i18n.Config{Dir: "l", Locales: both, Files: files(`[]`, vi)}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
	if _, err := i18n.New(i18n.Config{Dir: "nope", Locales: both, Files: files("[]", "[]")}); err == nil {
		t.Error("missing files must be reported")
	}
}
