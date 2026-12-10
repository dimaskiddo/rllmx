package handler

import (
	"testing"

	"github.com/dimaskiddo/rllmx/internal/rules"
)

// A rule string the engine cannot read answers 500 on every request, so a typo
// must fail here and not in production.
func TestEveryRuleTableIsReadableByTheEngine(t *testing.T) {
	tables := map[string]map[string]any{
		"login": loginRules, "changePassword": changePasswordRules, "logout": logoutRules,
		"comboCreate": comboCreateRules, "comboUpdate": comboUpdateRules, "comboPreset": comboPresetRules,
		"key": keyRules, "modelTest": modelTestRules, "alias": aliasRules, "aliasDelete": aliasDeleteRules,
		"customModel": customModelRules, "customModelQuery": customModelQueryRules,
		"disableModels": disableModelsRules, "enableModels": enableModelsRules, "clearCooldown": clearCooldownRules,
		"nodeCreate": nodeCreateRules, "nodeUpdate": nodeUpdateRules, "oauthState": oauthStateRules,
		"pricingReset": pricingResetRules, "providerValidate": providerValidateRules, "batch": batchRules,
		"nodeValidate": nodeValidateRules, "providerCreate": providerCreateRules, "bulkAdd": bulkAddRules,
		"providerUpdate": providerUpdateRules, "locale": localeRules, "sync": syncRules,
		"guardrailTest": guardrailTestRules, "userCreate": userCreateRules, "userUpdate": userUpdateRules,
	}
	for name, table := range tables {
		if _, known := rules.Check(map[string]any{}, table, nil); !known {
			t.Errorf("%s: a rule string names something the engine does not implement", name)
		}
	}
}
