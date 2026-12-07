// Token savers: the switches and their knobs. Each control writes its own key
// and the answer replaces the view, so the page never drifts from the store.
import { api, patchSettings } from "/static/js/ui/api.js";
import { t } from "/static/js/ui/i18n.js";
import { toast } from "/static/js/ui/toast.js";
import { formatMethods } from "/static/js/ui/format.js";
import { clampInt, setPath } from "/static/js/ui/fields.js";
import { loadModelChoices } from "./model-choices.js";

const levels = ["lite", "full", "ultra"];
const watermarkSkill = "watermarks-remover";
// maxRules is the server's cap, offered here so the add button stops there.
const maxRules = 32;
// defaultLimit is where a new rule starts: half the point where five tasks in six
// of one long agentic session finish, so a long task moves sooner (design doc 11).
const defaultLimit = 75;

function planForm(settings) {
  return {
    autoPlanEnabled: settings.autoPlanEnabled === true,
    autoPlanMode: settings.autoPlanMode || "auto",
    autoPlanComboId: settings.autoPlanComboId || "",
    autoCodeComboId: settings.autoCodeComboId || "",
    autoPlanComplexityThreshold: settings.autoPlanComplexityThreshold || 6,
    autoPlanSmartClassify: settings.autoPlanSmartClassify === true,
    autoPlanMaxTokens: settings.autoPlanMaxTokens || 800,
    autoPlanTimeoutMs: settings.autoPlanTimeoutMs || 15000,
    autoPlanShowInResponse: settings.autoPlanShowInResponse === true,
  };
}

function ruleRow(rule) {
  return { model: rule.model || "", target: rule.target || "", limit: String(rule.limit || "") };
}

window.Alpine.data("tokenSaverPage", () => Object.assign({
  loading: true,
  error: "",
  settings: {},
  // skill is the watermark remover's own switch. PATCH /api/settings answers with
  // the settings view, which has no field for a skill, so it is read from the
  // skills list and re-read after each write.
  skill: { enabled: false, mode: "always", locked: false, routable: false },
  // rules are the auto-switcher's rows as typed; the server checks them whole.
  rules: [],
  rulesError: "",
  rulesBusy: false,
  maxRules,
  choices: [],
  plan: planForm({}),
  combos: [],

  init() {
    this.load();
  },

  async load() {
    this.loading = true;
    this.error = "";
    try {
      this.settings = await api("/api/settings");
      this.rules = (this.settings.autoSwitchRules || []).map(ruleRow);
      this.plan = planForm(this.settings);
      this.combos = (await api("/api/combos").catch(() => ({ combos: [] }))).combos || [];
      await Promise.all([
        loadModelChoices({ combos: this.combos }).then((choices) => { this.choices = choices; }),
        this.loadSkill(),
      ]);
    } catch (err) {
      this.error = err.message;
    } finally {
      this.loading = false;
    }
  },

  async loadSkill() {
    try {
      const listing = await api("/api/skills");
      const found = (listing.skills || []).find((item) => item.id === watermarkSkill);
      this.skill = found ? { enabled: found.enabled === true, mode: found.mode || "always", locked: found.locked === true, routable: found.routable === true } : this.skill;
    } catch (err) {
      this.error = err.message;
    }
  },

  // setSkillBool and setSkillEnum write the remover's own key, then read the
  // switch back so the page shows what was stored, not what was typed.
  async setSkillBool(event) {
    const box = event.target;
    if (!(await this.patchSkill({ [watermarkSkill + "Enabled"]: box.checked }))) {
      box.checked = !box.checked;
    }
  },

  async setSkillMode(event) {
    if (!(await this.patchSkill({ [watermarkSkill + "RoutingMode"]: event.target.value }))) {
      event.target.value = this.skill.mode;
    }
  },

  async patchSkill(body) {
    try {
      await patchSettings(body);
    } catch (err) {
      toast().error(err.message);
      return false;
    }
    await this.loadSkill();
    return true;
  },

  bool(key) {
    return this.settings[key] === true;
  },

  addRule() {
    this.rules.push({ model: "", target: "", limit: String(defaultLimit) });
  },

  removeRule(index) {
    this.rules.splice(index, 1);
  },

  setRule(index, field, event) {
    this.rules[index][field] = event.target.value;
  },

  // saveRules sends every row; the server refuses the whole list when one row is
  // out of range, and the page shows what it said instead of a shorter list.
  async saveRules() {
    this.rulesError = "";
    const rows = [];
    for (const rule of this.rules) {
      const limit = parseInt(rule.limit, 10);
      if (isNaN(limit)) {
        this.rulesError = t("saver.autoSwitchNumbers");
        return;
      }
      rows.push({ model: rule.model.trim(), target: rule.target.trim(), limit });
    }
    this.rulesBusy = true;
    try {
      this.settings = await patchSettings({ autoSwitchRules: rows });
      this.rules = (this.settings.autoSwitchRules || []).map(ruleRow);
      toast().success(t("saver.autoSwitchSaved"));
    } catch (err) {
      this.rulesError = err.message;
    } finally {
      this.rulesBusy = false;
    }
  },

  setPlanField(path, event) {
    setPath(this.plan, path, event.target.value);
    this.savePlan(path, this.plan[path]);
  },

  setPlanBool(path, event) {
    this.plan[path] = event.target.checked;
    this.savePlan(path, event.target.checked);
  },

  // savePlan clamps a number to the server's bounds and puts the form back on the
  // stored values when the save is refused.
  async savePlan(key, value) {
    const bounds = {
      autoPlanComplexityThreshold: [1, 10, 6],
      autoPlanMaxTokens: [200, 4000, 800],
      autoPlanTimeoutMs: [1000, 60000, 15000],
    }[key];
    if (bounds) {
      value = clampInt(value, bounds[0], bounds[1]) ?? bounds[2];
      this.plan[key] = value;
    }
    if (!(await this.patch({ [key]: value }))) {
      this.plan = planForm(this.settings);
    }
  },

  text(key) {
    const value = this.settings[key];
    return value === undefined ? "" : value;
  },

  levels() {
    return levels;
  },

  // displayLevel shows a stored Chinese level as ultra here: the wenyan prompts
  // are offered only in a Chinese locale, as the reference does.
  displayLevel(key) {
    const value = this.settings[key] || "full";
    return value.indexOf("wenyan") === 0 ? "ultra" : value;
  },

  levelName(value) {
    return t("saver.level." + value);
  },

  levelDesc(value) {
    return t("saver.levelDesc." + value);
  },

  async patch(body) {
    try {
      this.settings = await patchSettings(body);
      return true;
    } catch (err) {
      toast().error(err.message);
      return false;
    }
  },

  // restore puts a text control back to the stored value after a failed save.
  restore(key, event, fallback) {
    event.target.value = this.text(key) === "" ? fallback || "" : this.text(key);
  },

  async setBool(key, event) {
    const box = event.target;
    if (!(await this.patch({ [key]: box.checked }))) {
      box.checked = !box.checked;
    }
  },

  // setLevelFrom saves the chosen level and puts the select back on the stored
  // one when the save is refused.
  async setLevelFrom(key, event) {
    if (!(await this.patch({ [key]: event.target.value }))) {
      event.target.value = this.displayLevel(key);
    }
  },

  async setText(key, event) {
    if (!(await this.patch({ [key]: event.target.value }))) {
      this.restore(key, event);
    }
  },

  // The server's integer rule refuses the text a number input holds.
  async setNumber(key, event) {
    const n = parseInt(event.target.value, 10);
    if (isNaN(n)) {
      this.restore(key, event);
      return;
    }
    if (!(await this.patch({ [key]: n }))) {
      this.restore(key, event);
    }
  },

  async setEnum(key, event) {
    if (!(await this.patch({ [key]: event.target.value }))) {
      this.restore(key, event, "always");
    }
  },

}, formatMethods));
