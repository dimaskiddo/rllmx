// Guardrails: what is checked in outbound prompts and what happens to a match.
// The page edits one document, the guardrails setting, and saves it whole; the
// server validates it with the same code the request path compiles it with.
import { api, patchSettings } from "/static/js/ui/api.js";
import { t } from "/static/js/ui/i18n.js";
import { toast } from "/static/js/ui/toast.js";
import { formatMethods } from "/static/js/ui/format.js";
import { fieldMethods } from "/static/js/ui/fields.js";

const modes = ["off", "detect", "redact", "mask", "block"];
// maxRules mirrors the server's cap so the add button stops there.
const maxRules = 32;

function detectorRow(info, saved) {
  const own = (saved && saved[info.id]) || {};
  return {
    id: info.id,
    category: info.category,
    defaultOn: info.defaultOn === true,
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
  mode: "off",
  modes,
  detectors: [],
  rules: [],
  maxRules,
  allow: { providers: [], models: [], hosts: [], nets: [] },
  sample: "",
  result: null,
  testing: false,

  init() {
    this.load();
  },

  async load() {
    this.loading = true;
    this.error = "";
    try {
      const [view, info] = await Promise.all([api("/api/settings"), api("/api/guardrails")]);
      const doc = view.guardrails || {};
      this.mode = modes.indexOf(doc.mode) >= 0 ? doc.mode : "off";
      this.detectors = (info.detectors || []).map((d) => detectorRow(d, doc.detectors));
      this.rules = (doc.rules || []).map(ruleRow);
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

  get enforcing() {
    return this.mode === "redact" || this.mode === "mask" || this.mode === "block";
  },

  // A detector is found by id: the page lists the secrets and the personal data
  // apart, so a row's place in either list is not its place in the whole.
  detector(id) {
    return this.detectors.find((d) => d.id === id);
  },

  setDetectorEnabled(id, event) {
    this.detector(id).enabled = event.target.checked;
  },

  setRuleEnabled(index, event) {
    this.rules[index].enabled = event.target.checked;
  },

  setDetectorAction(id, event) {
    this.detector(id).action = event.target.value;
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
  // not written, so a later change to a default reaches it.
  document() {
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
    const rules = this.rules.map((r) => {
      const out = { name: r.name.trim(), kind: r.kind, pattern: r.pattern };
      if (r.action) {
        out.action = r.action;
      }
      if (!r.enabled) {
        out.enabled = false;
      }
      return out;
    });
    return { mode: this.mode, detectors, rules };
  },

  async save() {
    this.busy = true;
    this.error = "";
    try {
      await patchSettings({ guardrails: this.document() });
      toast().success(t("guardrails.saved"));
      await this.load();
    } catch (err) {
      this.error = err.message;
    } finally {
      this.busy = false;
    }
  },

  // test runs the page's unsaved settings over the sample. Nothing is stored.
  async test() {
    this.testing = true;
    this.error = "";
    this.result = null;
    try {
      const out = await api("/api/guardrails/test", { method: "POST", body: { text: this.sample, config: this.document() } });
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
