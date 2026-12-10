// Guardrails: what is checked in outbound prompts and what happens to a match.
// The page edits one document, the guardrails setting, and the server validates
// it with the same code the request path compiles it with. The mode and the
// detectors save as they change; the custom rules save with their own button,
// so a half-written rule is never stored by a toggle.
import { api, patchSettings } from "/static/js/ui/api.js";
import { ask } from "/static/js/ui/dialog.js";
import { t } from "/static/js/ui/i18n.js";
import { toast } from "/static/js/ui/toast.js";
import { formatMethods } from "/static/js/ui/format.js";
import { fieldMethods } from "/static/js/ui/fields.js";

const modes = ["off", "detect", "redact", "mask", "block", "custom"];
// fixedModes are the modes whose action every detector follows, except the ones
// the server marks as keeping their own.
const fixedModes = ["redact", "mask", "block"];
// maxRules mirrors the server's cap so the add button stops there.
const maxRules = 32;

function detectorRow(info, saved) {
  const own = (saved && saved[info.id]) || {};
  return {
    id: info.id,
    category: info.category,
    defaultOn: info.defaultOn === true,
    ownAction: info.ownAction === true,
    enabled: own.enabled === undefined ? info.defaultOn : own.enabled === true,
    action: own.action || "",
  };
}

function ruleRow(rule) {
  return {
    name: rule.name || "",
    kind: rule.kind || "regex",
    pattern: rule.pattern || "",
    action: rule.action || "",
    enabled: rule.enabled !== false,
  };
}

window.Alpine.data("guardrailsPage", () => Object.assign({
  loading: true,
  busy: false,
  error: "",
  mode: "detect",
  modes,
  detectors: [],
  rules: [],
  savedRules: [],
  queue: Promise.resolve(),
  maxRules,
  allow: { providers: [], models: [], hosts: [], nets: [] },
  sample: "",
  result: null,
  testing: false,

  init() {
    this.load();
  },

  // load reads the page's state. keepRules leaves the rules being edited alone,
  // for a reload that follows a refused autosave.
  async load(keepRules) {
    this.loading = !keepRules;
    this.error = "";
    try {
      const [view, info] = await Promise.all([api("/api/settings"), api("/api/guardrails")]);
      const doc = view.guardrails || {};
      this.mode = modes.indexOf(doc.mode) >= 0 ? doc.mode : "detect";
      this.detectors = (info.detectors || []).map((d) => detectorRow(d, doc.detectors));
      this.savedRules = (doc.rules || []).map(ruleRow);
      if (!keepRules) {
        this.rules = this.savedRules.map(ruleRow);
      }
      this.allow = info.allow || this.allow;
    } catch (err) {
      this.error = err.message;
    } finally {
      this.loading = false;
    }
  },

  // byCategory lists one group's detectors, so the page shows secrets and
  // personal data apart.
  byCategory(category) {
    return this.detectors.filter((d) => d.category === category);
  },

  get exempt() {
    const a = this.allow;
    return [].concat(a.providers || [], a.models || [], a.hosts || [], a.nets || []);
  },

  // rulesDirty is true while the rules differ from what the server holds.
  get rulesDirty() {
    return JSON.stringify(this.rules) !== JSON.stringify(this.savedRules);
  },

  // actionEditable is true when a detector's own action counts: under the custom
  // mode, or for a detector the server says keeps its own.
  actionEditable(d) {
    return this.mode === "custom" || d.ownAction;
  },

  // actionOf is the action the request path will apply to a detector, so the
  // page never shows one that the server ignores.
  actionOf(d) {
    if (this.actionEditable(d)) {
      return d.action || "detect";
    }
    return fixedModes.indexOf(this.mode) >= 0 ? this.mode : "detect";
  },

  // setMode saves the mode the moment it is picked. Block refuses requests, so
  // it asks first, since no Save button stands between a click and a refusal.
  async setMode(event) {
    const mode = event.target.value;
    if (mode === this.mode) {
      return;
    }
    const before = this.mode;
    this.mode = mode;
    if (mode === "block") {
      const yes = await ask({ title: t("guardrails.blockTitle"), message: t("guardrails.blockBody"), danger: true, confirm: t("guardrails.blockConfirm") });
      if (!yes) {
        this.mode = before;
        event.target.value = before;
        return;
      }
    }
    await this.autosave();
  },

  // A detector is found by id: the page lists the secrets and the personal data
  // apart, so a row's place in either list is not its place in the whole.
  detector(id) {
    return this.detectors.find((d) => d.id === id);
  },

  setDetectorEnabled(id, event) {
    this.detector(id).enabled = event.target.checked;
    return this.autosave();
  },

  setRuleEnabled(index, event) {
    this.rules[index].enabled = event.target.checked;
  },

  setDetectorAction(id, event) {
    this.detector(id).action = event.target.value;
    return this.autosave();
  },

  setRule(index, field, event) {
    this.rules[index][field] = event.target.value;
  },

  addRule() {
    this.rules.push({ name: "", kind: "regex", pattern: "", action: "", enabled: true });
  },

  removeRule(index) {
    this.rules.splice(index, 1);
  },

  // document builds what the server stores. A detector left at its default is
  // not written, so a later change to a default reaches it. Its own action is
  // kept in every mode, so going back to the custom mode finds it again.
  document(rules) {
    const detectors = {};
    for (const d of this.detectors) {
      const info = {};
      if (d.enabled !== d.defaultOn) {
        info.enabled = d.enabled;
      }
      if (d.action) {
        info.action = d.action;
      }
      if (Object.keys(info).length > 0) {
        detectors[d.id] = info;
      }
    }
    const list = rules.map((r) => {
      const out = { name: r.name.trim(), kind: r.kind, pattern: r.pattern };
      if (r.action) {
        out.action = r.action;
      }
      if (!r.enabled) {
        out.enabled = false;
      }
      return out;
    });
    return { mode: this.mode, detectors, rules: list };
  },

  // autosave stores the mode and the detectors with the rules the server already
  // holds. Saves run one after another so quick changes arrive in order; a
  // refused one reads the page again, so no control keeps a value that was not
  // stored.
  autosave() {
    this.result = null;
    this.queue = this.queue.then(async () => {
      try {
        await patchSettings({ guardrails: this.document(this.savedRules) });
      } catch (err) {
        toast().error(err.message);
        await this.load(true);
      }
    });
    return this.queue;
  },

  // saveRules stores the rules with the mode and detectors as they are now. It
  // joins the same line as autosave: a toggle still in flight carries the old
  // rules, and landing after this write it would put them back.
  saveRules() {
    this.busy = true;
    this.error = "";
    const rules = this.rules.map(ruleRow);
    this.queue = this.queue.then(async () => {
      try {
        await patchSettings({ guardrails: this.document(rules) });
        this.savedRules = rules;
        toast().success(t("guardrails.saved"));
      } catch (err) {
        this.error = err.message;
      } finally {
        this.busy = false;
      }
    });
    return this.queue;
  },

  // test runs the page's unsaved settings over the sample. Nothing is stored.
  async test() {
    this.testing = true;
    this.error = "";
    this.result = null;
    try {
      const out = await api("/api/guardrails/test", { method: "POST", body: { text: this.sample, config: this.document(this.rules) } });
      this.result = out;
    } catch (err) {
      this.error = err.message;
    } finally {
      this.testing = false;
    }
  },

  get findings() {
    return this.result ? this.result.findings || [] : [];
  },
}, formatMethods, fieldMethods));
