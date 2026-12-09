package videogen

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The owner's keys are vault secrets named after their provider, the first `video-seedance`, the next
// `video-seedance-2`, and so on, read at each call, as the speech keys are (speech/pool.go:22-66); a call asks a
// provider's keys least recently used first.

// keyPrefix starts the name of every key's secret.
const keyPrefix = "video-"

// Key is one of the owner's API keys for a provider, as the vault holds it.
type Key struct {
	Provider string
	// Name is the vault secret's name (KeyName).
	Name  string
	Value string
}

// KeyName is the vault secret of a provider's nth key, from 1.
func KeyName(provider string, n int) string {
	if n <= 1 {
		return keyPrefix + provider
	}

	return keyPrefix + provider + "-" + strconv.Itoa(n)
}

// ParseKeyName reads a key's secret name: its provider and its number.
func ParseKeyName(name string) (provider string, n int, ok bool) {
	rest, found := strings.CutPrefix(name, keyPrefix)
	if !found {
		return "", 0, false
	}

	n = 1

	if head, tail, cut := strings.Cut(rest, "-"); cut {
		number, err := strconv.Atoi(tail)
		if err != nil || number < 2 || strconv.Itoa(number) != tail {
			return "", 0, false
		}

		rest, n = head, number
	}

	if !slices.Contains(Providers(), rest) {
		return "", 0, false
	}

	return rest, n, true
}

// NextKeyName is the name a provider's new key takes: the lowest number no secret of the vault has.
func NextKeyName(provider string, taken []string) string {
	for n := 1; ; n++ {
		if !slices.Contains(taken, KeyName(provider, n)) {
			return KeyName(provider, n)
		}
	}
}

// keys reads the owner's keys, by provider, in the order of their numbers.
func (s *Service) keys(ctx context.Context) (map[string][]Key, error) {
	if s.cfg.Keys == nil {
		return map[string][]Key{}, nil
	}

	all, err := s.cfg.Keys(ctx)
	if err != nil {
		s.cfg.Logger.ErrorContext(ctx, "reading the video keys", slog.String("event", "videogen.keys_failed"),
			slog.String("error", err.Error()))

		return nil, fmt.Errorf("reading the video keys: %w", err)
	}

	out := map[string][]Key{}

	for _, k := range all {
		if k.Value != "" && slices.Contains(Providers(), k.Provider) {
			out[k.Provider] = append(out[k.Provider], k)
		}
	}

	for _, ks := range out {
		slices.SortFunc(ks, func(a, b Key) int { return cmp.Compare(keyNumber(a.Name), keyNumber(b.Name)) })
	}

	return out, nil
}

func keyNumber(name string) int {
	_, n, _ := ParseKeyName(name)

	return n
}

// leastRecentlyUsed orders a provider's keys: one never asked first, then the one asked longest ago; the numbers
// break ties.
func (s *Service) leastRecentlyUsed(keys []Key) []Key {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := slices.Clone(keys)
	slices.SortStableFunc(out, func(a, b Key) int { return s.lastUsed[a.Name].Compare(s.lastUsed[b.Name]) })

	return out
}

// use notes that a key is being asked now.
func (s *Service) use(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.lastUsed[name] = s.cfg.Clock.Now()
}

func (s *Service) lastUse(name string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.lastUsed[name]
}

// KeyState is one of a provider's keys as the settings show it; never its value.
type KeyState struct {
	Name     string
	LastUsed time.Time
}

// Link is a provider as the settings show it.
type Link struct {
	Provider string
	On       bool
	Model    string
	// Keys are its keys, in the order a request asks them now.
	Keys []KeyState
}

// Chain is every provider in the owner's order, with its switch, model and keys.
func (s *Service) Chain(ctx context.Context) ([]Link, error) {
	set, err := s.settings(ctx)
	if err != nil {
		return nil, err
	}

	keys, err := s.keys(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]Link, 0, len(Providers()))

	for _, p := range set.Ordered() {
		l := Link{Provider: p, On: !slices.Contains(set.Off, p), Model: set.Model(p), Keys: []KeyState{}}

		for _, k := range s.leastRecentlyUsed(keys[p]) {
			l.Keys = append(l.Keys, KeyState{Name: k.Name, LastUsed: s.lastUse(k.Name)})
		}

		out = append(out, l)
	}

	return out, nil
}
