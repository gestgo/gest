// Package i18n translates messages, including plural forms.
//
// Each locale has one JSON file named after it, such as vi.json:
//
//	[{"key": "hello", "trans": "Chào {0}"},
//	 {"key": "days", "trans": "còn {0} ngày", "type": "Cardinal", "rule": "Other"}]
package i18n

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"

	"github.com/go-playground/locales"
	ut "github.com/go-playground/universal-translator"
	"golang.org/x/text/language"

	"github.com/gestgo/gest/package/core/gest"
)

// Config lists the translations. All mistakes are reported at start-up.
type Config struct {
	// Files holds the JSON files, for example an embed.FS.
	Files fs.FS
	// Dir is the directory inside Files. The default is its root.
	Dir string
	// Locales are the supported languages, for example en.New() and vi.New().
	// The first is the fallback.
	Locales []locales.Translator
}

type entry struct {
	Key      string `json:"key"`
	Trans    string `json:"trans"`
	Type     string `json:"type"`
	Rule     string `json:"rule"`
	Override bool   `json:"override"`
}

var rules = map[string]locales.PluralRule{
	"Zero": locales.PluralRuleZero, "One": locales.PluralRuleOne, "Two": locales.PluralRuleTwo,
	"Few": locales.PluralRuleFew, "Many": locales.PluralRuleMany, "Other": locales.PluralRuleOther,
}

// Service translates.
type Service struct {
	ut      *ut.UniversalTranslator
	names   []string
	matcher language.Matcher
}

// Module exports *Service everywhere.
func Module(cfg Config) *gest.Module {
	return gest.NewModule("i18n", gest.Global(), gest.Providers(gest.Value(cfg), New), gest.Exports[*Service]())
}

// New loads the translations.
func New(cfg Config) (*Service, error) {
	if len(cfg.Locales) == 0 || cfg.Files == nil {
		return nil, errors.New("i18n: Config needs Files and at least one locale")
	}
	s := &Service{ut: ut.New(cfg.Locales[0], cfg.Locales...)}
	var tags []language.Tag
	for _, l := range cfg.Locales {
		tag, err := language.Parse(l.Locale())
		if err != nil {
			return nil, fmt.Errorf("i18n: locale %q: %w", l.Locale(), err)
		}
		tags = append(tags, tag)
		s.names = append(s.names, l.Locale())
		if err := s.load(cfg, l.Locale()); err != nil {
			return nil, err
		}
	}
	s.matcher = language.NewMatcher(tags)
	return s, nil
}

func (s *Service) load(cfg Config, locale string) error {
	file := path.Join(cfg.Dir, locale+".json")
	b, err := fs.ReadFile(cfg.Files, file)
	if err != nil {
		return fmt.Errorf("i18n: %w", err)
	}
	var entries []entry
	if err := json.Unmarshal(b, &entries); err != nil {
		return fmt.Errorf("i18n: %s: %w", file, err)
	}
	t, _ := s.ut.GetTranslator(locale)
	for _, e := range entries {
		rule, known := rules[e.Rule]
		if e.Type != "" && !known {
			return fmt.Errorf("i18n: %s: %q has unknown plural rule %q", file, e.Key, e.Rule)
		}
		switch e.Type {
		case "":
			err = t.Add(e.Key, e.Trans, e.Override)
		case "Cardinal":
			err = t.AddCardinal(e.Key, e.Trans, rule, e.Override)
		case "Ordinal":
			err = t.AddOrdinal(e.Key, e.Trans, rule, e.Override)
		case "Range":
			err = t.AddRange(e.Key, e.Trans, rule, e.Override)
		default:
			err = fmt.Errorf("%q has unknown type %q", e.Key, e.Type)
		}
		if err != nil {
			return fmt.Errorf("i18n: %s: %w", file, err)
		}
	}
	if err := t.VerifyTranslations(); err != nil {
		return fmt.Errorf("i18n: %s: %w", file, err)
	}
	return nil
}

// Locale picks the best supported locale for an Accept-Language value.
func (s *Service) Locale(acceptLanguage string) string {
	tags, _, err := language.ParseAcceptLanguage(acceptLanguage)
	if err != nil {
		return s.names[0]
	}
	_, i, _ := s.matcher.Match(tags...)
	return s.names[i]
}

// LocaleFrom picks the locale of the request being handled.
func (s *Service) LocaleFrom(ctx context.Context) string {
	if ec, ok := gest.FromContext(ctx); ok {
		return s.Locale(ec.Header("Accept-Language"))
	}
	return s.names[0]
}

// find falls back to the first locale when a translation is missing, and to
// the key itself after that, so that callers always have something to show.
func (s *Service) find(locale, key string, f func(ut.Translator) (string, error)) string {
	t, _ := s.ut.GetTranslator(locale)
	for _, t := range []ut.Translator{t, s.ut.GetFallback()} {
		if out, err := f(t); err == nil {
			return out
		}
	}
	return key
}

// T translates key. Params replace {0}, {1} and so on.
func (s *Service) T(locale, key string, params ...string) string {
	return s.find(locale, key, func(t ut.Translator) (string, error) { return t.T(key, params...) })
}

// Cardinal translates a key whose form depends on an amount. digits is the
// number of decimals in num, and param is num as it should be shown.
func (s *Service) Cardinal(locale, key string, num float64, digits uint64, param string) string {
	return s.find(locale, key, func(t ut.Translator) (string, error) { return t.C(key, num, digits, param) })
}

// Ordinal translates a key whose form depends on a position, such as 1st.
func (s *Service) Ordinal(locale, key string, num float64, digits uint64, param string) string {
	return s.find(locale, key, func(t ut.Translator) (string, error) { return t.O(key, num, digits, param) })
}

// Range translates a key whose form depends on a range, such as 1-2 days.
func (s *Service) Range(locale, key string, from float64, fromDigits uint64, to float64, toDigits uint64, fromParam, toParam string) string {
	return s.find(locale, key, func(t ut.Translator) (string, error) {
		return t.R(key, from, fromDigits, to, toDigits, fromParam, toParam)
	})
}
