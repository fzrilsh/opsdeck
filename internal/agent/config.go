package agent

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
)

const (
	ProviderGoogle = "google"
	ProviderGroq   = "groq"

	TierT2Default = "T2_DEFAULT"
	TierT3Heavy   = "T3_HEAVY"
	TierT1Utility = "T1_UTILITY"
	TierEmbedding = "EMBEDDING"
	TierSTT       = "STT"
)

type ModelSpec struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

type AgentConfigSnapshot struct {
	Pools              map[string][]ModelSpec `json:"pools"`
	SystemInstructions string                 `json:"systemInstructions"`
}

func DefaultPools() map[string][]ModelSpec {
	return map[string][]ModelSpec{
		TierT2Default: {
			{Provider: ProviderGoogle, Model: "gemini-3.5-flash-lite"},
			{Provider: ProviderGoogle, Model: "gemini-3.1-flash-lite-preview"},
			{Provider: ProviderGroq, Model: "openai/gpt-oss-20b"},
			{Provider: ProviderGroq, Model: "openai/gpt-oss-120b"},
		},
		TierT3Heavy: {
			{Provider: ProviderGoogle, Model: "gemini-3-flash-preview"},
			{Provider: ProviderGoogle, Model: "gemini-3.5-flash-lite"},
			{Provider: ProviderGroq, Model: "openai/gpt-oss-120b"},
		},
		TierT1Utility: {
			{Provider: ProviderGoogle, Model: "gemini-3.5-flash-lite"},
			{Provider: ProviderGroq, Model: "openai/gpt-oss-20b"},
		},
		TierEmbedding: {
			{Provider: ProviderGoogle, Model: "gemini-embedding-001"},
		},
		TierSTT: {
			{Provider: ProviderGroq, Model: "whisper-large-v3-turbo"},
		},
	}
}

var deprecatedModelReplacements = map[string]string{
	"llama-3.1-8b-instant":    "openai/gpt-oss-20b",
	"llama-3.3-70b-versatile": "openai/gpt-oss-120b",
	"gemini-2.5-flash":        "gemini-3.5-flash-lite",
	"gemini-2.5-flash-lite":   "gemini-3.5-flash-lite",
}

func MaskKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) >= 12 {
		return raw[:6] + "..." + raw[len(raw)-4:]
	}
	if len(raw) >= 5 {
		return "***" + raw[len(raw)-4:]
	}
	if raw == "" {
		return ""
	}
	return "***"
}

func LoadConfigSnapshot(store *Store) AgentConfigSnapshot {
	snap := AgentConfigSnapshot{
		Pools: DefaultPools(),
	}
	if store == nil {
		return snap
	}
	raw, err := store.GetSetting("agent_config")
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return snap
		}
		return snap
	}
	var saved AgentConfigSnapshot
	if err := json.Unmarshal([]byte(raw), &saved); err != nil {
		return snap
	}
	migrated := false
	if len(saved.Pools) > 0 {
		for tier, list := range saved.Pools {
			cleaned := make([]ModelSpec, 0, len(list))
			seen := make(map[string]bool, len(list))
			for _, spec := range list {
				p := strings.ToLower(strings.TrimSpace(spec.Provider))
				m := strings.TrimSpace(spec.Model)
				if p == ProviderGroq || p == ProviderGoogle {
					if repl, old := deprecatedModelReplacements[m]; old {
						m = repl
						migrated = true
					}
				}
				if (p == ProviderGoogle || p == ProviderGroq) && m != "" {
					key := p + "/" + m
					if seen[key] {
						migrated = true
						continue
					}
					seen[key] = true
					cleaned = append(cleaned, ModelSpec{Provider: p, Model: m})
				}
			}
			if len(cleaned) > 0 {
				snap.Pools[tier] = cleaned
			}
		}
	}
	snap.SystemInstructions = strings.TrimSpace(saved.SystemInstructions)
	if migrated {
		if b, err := json.Marshal(snap); err == nil {
			_ = store.SetSetting("agent_config", string(b))
		}
	}
	return snap
}

func ClearStaleModelErrors(store *Store) {
	if store == nil || store.db == nil {
		return
	}
	_, _ = store.db.Exec(
		`UPDATE provider_keys SET last_error = '', cooldown_until = '' WHERE last_error LIKE '%llama-3.1-8b-instant%' OR last_error LIKE '%llama-3.3-70b-versatile%' OR last_error LIKE '%gemini-2.5-flash%' OR last_error LIKE '%gemini-2.5-flash-lite%'`,
	)
}

func SaveConfigSnapshot(store *Store, snap AgentConfigSnapshot) (AgentConfigSnapshot, error) {
	defaults := DefaultPools()
	normalized := AgentConfigSnapshot{
		Pools:              make(map[string][]ModelSpec),
		SystemInstructions: strings.TrimSpace(snap.SystemInstructions),
	}
	for tier, defList := range defaults {
		inList := snap.Pools[tier]
		cleaned := make([]ModelSpec, 0, len(inList))
		for _, spec := range inList {
			p := strings.ToLower(strings.TrimSpace(spec.Provider))
			m := strings.TrimSpace(spec.Model)
			if (p == ProviderGoogle || p == ProviderGroq) && m != "" {
				cleaned = append(cleaned, ModelSpec{Provider: p, Model: m})
			}
		}
		if len(cleaned) == 0 {
			cleaned = defList
		}
		normalized.Pools[tier] = cleaned
	}
	b, err := json.Marshal(normalized)
	if err != nil {
		return AgentConfigSnapshot{}, err
	}
	if err := store.SetSetting("agent_config", string(b)); err != nil {
		return AgentConfigSnapshot{}, err
	}
	return normalized, nil
}

func SeedInitialKeysFromEnv(store *Store) {
	if store == nil {
		return
	}
	count, err := store.CountProviderKeys()
	if err != nil || count > 0 {
		return
	}
	if g := strings.TrimSpace(os.Getenv("GOOGLE_AI_API_KEY")); g != "" {
		_, _ = store.CreateProviderKey(ProviderGoogle, "Env Google AI Key", g, 0)
	}
	if q := strings.TrimSpace(os.Getenv("GROQ_API_KEY")); q != "" {
		_, _ = store.CreateProviderKey(ProviderGroq, "Env Groq Key", q, 0)
	}
}
