package envfile

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// AIChoices defines the shared AI settings accepted by PinProfit.
func AIChoices(key string) []string {
	switch key {
	case "LLM_PROVIDER":
		return []string{"openrouter", "openai"}
	case "TEXT_OPENROUTER_MODE":
		return []string{"standard", "batch"}
	case "PIN_OPENROUTER_MODE":
		return []string{"fal", "standard"}
	case "PIN_FAL_QUALITY", "PIN_OPENROUTER_QUALITY":
		return []string{"low", "medium", "high", "xhigh", "max", "auto"}
	case "TEXT_OPENAI_MODE":
		return []string{"standard", "flex", "batch"}
	case "PIN_OPENAI_MODE":
		return []string{"standard", "batch"}
	case "PIN_OPENAI_QUALITY":
		return []string{"low", "medium", "high", "xhigh", "max", "api_default"}
	case "PIN_OPENAI_COMPLEXITY":
		return []string{"low", "medium", "high", "api_default"}
	}
	return nil
}

func validateAISetting(key, value string) error {
	if choices := AIChoices(key); len(choices) != 0 {
		if !slices.Contains(choices, value) {
			return fmt.Errorf("%s: choose one of the permitted values", key)
		}
		return nil
	}
	switch key {
	case "TEXT_OPENAI_MODEL", "PIN_OPENAI_MODEL", "TEXT_OPENROUTER_MODEL", "PIN_FAL_MODEL", "PIN_OPENROUTER_MODEL":
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s: model must not be empty", key)
		}
	case "TEXT_OPENAI_BATCH_MAX_SIZE", "PIN_OPENAI_BATCH_MAX_SIZE", "OPENAI_BATCH_MAX_RETRIES", "OPENAI_BATCH_RETRY_DELAY", "OPENAI_BATCH_POLL_INTERVAL", "OPENAI_BATCH_STALL_ALERT_MIN":
		n, err := strconv.ParseUint(value, 10, 63)
		min := uint64(1)
		if key == "OPENAI_BATCH_MAX_RETRIES" {
			min = 0
		}
		if err != nil || n < min || ((key == "TEXT_OPENAI_BATCH_MAX_SIZE" || key == "PIN_OPENAI_BATCH_MAX_SIZE") && n > 50000) {
			return fmt.Errorf("%s: invalid integer or out of range", key)
		}
	}
	return nil
}

// validateAISettings checks configured values before applying the AI group.
func validateAISettings(values map[string]string) error {
	direct := strings.TrimSpace(values["LLM_PROVIDER"]) == "openai"
	if !direct {
		prefix := "PIN_FAL_"
		if values["PIN_OPENROUTER_MODE"] == "standard" {
			prefix = "PIN_OPENROUTER_"
		}
		model, quality := values[prefix+"MODEL"], values[prefix+"QUALITY"]
		if (model == "openai/gpt-image-2" || model == "openai/gpt-image-2/edit") && (quality == "xhigh" || quality == "max") {
			return fmt.Errorf("%sQUALITY: GPT Image 2 supports low, medium, high or auto", prefix)
		}
	}
	for _, key := range []string{
		"LLM_PROVIDER", "TEXT_OPENROUTER_MODEL", "TEXT_OPENROUTER_MODE",
		"PIN_OPENROUTER_MODEL", "PIN_OPENROUTER_MODE", "PIN_OPENROUTER_QUALITY", "PIN_FAL_MODEL", "PIN_FAL_QUALITY", "TEXT_OPENAI_MODEL",
		"TEXT_OPENAI_MODE", "PIN_OPENAI_MODEL", "PIN_OPENAI_MODE",
		"PIN_OPENAI_QUALITY", "PIN_OPENAI_COMPLEXITY", "TEXT_OPENAI_BATCH_MAX_SIZE",
		"PIN_OPENAI_BATCH_MAX_SIZE", "OPENAI_BATCH_MAX_RETRIES", "OPENAI_BATCH_RETRY_DELAY",
		"OPENAI_BATCH_POLL_INTERVAL", "OPENAI_BATCH_STALL_ALERT_MIN",
	} {
		if direct && (strings.Contains(key, "_OPENROUTER_") || strings.HasPrefix(key, "PIN_FAL_")) {
			continue
		}
		if value := values[key]; value != "" {
			if err := validateAISetting(key, value); err != nil {
				return err
			}
		}
	}
	return nil
}
