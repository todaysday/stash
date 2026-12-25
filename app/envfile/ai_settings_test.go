package envfile

import (
	"strings"
	"testing"
)

func TestAISettingsPreflight(t *testing.T) {
	valid := map[string]string{
		"LLM_PROVIDER": "openrouter", "TEXT_OPENROUTER_MODEL": "openai/gpt-6-luna",
		"TEXT_OPENROUTER_MODE": "batch", "PIN_OPENROUTER_MODE": "fal",
		"PIN_OPENROUTER_MODEL": "openai/gpt-image-2.6-sunburst",
		"PIN_OPENAI_QUALITY":   "low", "TEXT_OPENAI_BATCH_MAX_SIZE": "50",
	}
	if err := validateAISettings(valid); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"TEXT_OPENROUTER_MODEL": " ", "PIN_OPENROUTER_MODEL": " ",
		"TEXT_OPENROUTER_MODE": "flex", "PIN_OPENROUTER_MODE": "invalid",
		"TEXT_OPENAI_BATCH_MAX_SIZE": "50001",
	} {
		t.Run(key, func(t *testing.T) {
			if err := validateAISettings(map[string]string{key: value}); err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("expected error for %s, got %v", key, err)
			}
		})
	}
	if err := validateAISettings(nil); err != nil {
		t.Fatalf("unset settings should use runtime defaults: %v", err)
	}
}

func TestDirectOpenAIApplyIgnoresInactiveImageProviders(t *testing.T) {
	values := map[string]string{
		"LLM_PROVIDER": "openai", "PIN_OPENAI_MODEL": "custom-model", "PIN_OPENAI_MODE": "batch",
		"PIN_FAL_MODEL": "openai/gpt-image-2/edit", "PIN_FAL_QUALITY": "max",
		"PIN_OPENROUTER_MODE": "invalid", "TEXT_OPENROUTER_MODE": "invalid",
	}
	if err := validateAISettings(values); err != nil {
		t.Fatal(err)
	}
	values["PIN_OPENAI_MODE"] = "invalid"
	if err := validateAISettings(values); err == nil {
		t.Fatal("invalid active mode accepted")
	}
}
