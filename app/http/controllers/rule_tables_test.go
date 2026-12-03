package controllers

import (
	"context"
	"testing"

	"rllmx/app/rules"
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
		"userCreate": userCreateRules, "userUpdate": userUpdateRules,
	}
	for name, table := range tables {
		if _, err := rules.Engine().Make(context.Background(), map[string]any{}, table); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
