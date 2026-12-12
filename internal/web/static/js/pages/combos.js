// Combos: an ordered model list with a routing strategy, and the suggest dialog
// that ranks live models into one.
import { api, patchSettings } from "/static/js/ui/api.js";
import { ask } from "/static/js/ui/dialog.js";
import { copy } from "/static/js/ui/copy.js";
import { t } from "/static/js/ui/i18n.js";
import { toast } from "/static/js/ui/toast.js";
import { formatMethods, compactTokens } from "/static/js/ui/format.js";
import { setPath } from "/static/js/ui/fields.js";
import { modelEditorMethods } from "./combo-models.js";
import { fieldMethods } from "/static/js/ui/fields.js";
import { invalidateModelChoices, loadModelChoices, modelCapabilities, normalizeModelID } from "./model-choices.js";

const emptyWeights = { reliability: 0.4, latency: 0.3, cost: 0.2, quality: 0.1 };

const strategyKeys = { fallback: "combos.fallback", "round-robin": "combos.roundRobin", smart: "combos.smart", fusion: "combos.fusion" };

function emptyForm() {
  return { mode: "create", id: "", was: "", name: "", models: [], add: "", firstToken: "", grace: "", error: "", busy: false };
}

// readSeconds turns a box's text into stored milliseconds: "" when the box is
// empty, null when the text is not a number inside low..high.
function readSeconds(raw, low, high) {
  const text = raw.trim();
  if (text === "") {
    return "";
  }
  const seconds = Number(text);
  return Number.isFinite(seconds) && seconds >= low && seconds <= high ? Math.round(seconds * 1000) : null;
}

function emptySuggest() {
  return { weights: Object.assign({}, emptyWeights), prompt: "", limit: 3, name: "", busy: false, error: "", models: [], tested: [], summary: {}, };
}

window.Alpine.data("combosPage", () => Object.assign({
  loading: true,
  error: "",
  combos: [],
  byName: {},
  choices: [],
  visionChoices: [],
  audioChoices: [],
  capsBy: {},
  adapter: null,
  adapterAdd: { vision: "", audioInput: "" },
  strategies: {},
  globalStrategy: "fallback",
  search: "",
  form: emptyForm(),
  suggest: emptySuggest(),
  suggestSeq: 0,


  async init() {
    invalidateModelChoices();
    await this.load();
  },

  // load shows "Loading" only the first time. A later load, after a save or a
  // switch, swaps the data under what is already on screen instead of blanking
  // the page and losing the reader's place.
  async load() {
    this.error = "";
    try {
      const [combos, settings, models] = await Promise.all([
        api("/api/combos"),
        api("/api/settings"),
        api("/api/models").catch(() => ({ models: [] })),
      ]);
      const choices = await loadModelChoices({ models: models.models || [], combos: combos.combos || [] });
      this.capsBy = modelCapabilities();
      const caps = this.capsBy;
      this.visionChoices = choices.filter((name) => caps[name] && caps[name].vision === true);
      this.audioChoices = choices.filter((name) => caps[name] && caps[name].audio === true);
      this.combos = combos.combos || [];
      this.byName = Object.fromEntries(this.combos.map((c) => [c.name, c]));
      this.choices = choices;
      this.adapter = this.adapterFrom(settings.capacityAdapter);
      this.strategies = settings.comboStrategies || {};
      this.globalStrategy = settings.routingEnabled === false ? "fallback" : (settings.comboStrategy || "fallback");
    } catch (err) {
      this.error = err.message;
    } finally {
      this.loading = false;
    }
  },

  visible() {
    const q = this.search.trim().toLowerCase();
    if (!q) {
      return this.combos;
    }
    return this.combos.filter((c) => c.name.toLowerCase().indexOf(q) >= 0 || c.models.some((m) => m.toLowerCase().indexOf(q) >= 0));
  },

  // adapterFrom reads the stored capacity adapter into the two blocks this page
  // offers. The other kinds it accepts stay as stored and are not edited here.
  adapterFrom(raw) {
    const out = { vision: { enabled: false, roundRobin: false, models: [] }, audioInput: { enabled: false, roundRobin: false, models: [] } };
    for (const kind of Object.keys(out)) {
      const entry = raw && raw[kind];
      if (!entry) {
        continue;
      }
      out[kind].enabled = entry.enabled === true;
      out[kind].roundRobin = entry.roundRobin === true;
      out[kind].models = Array.isArray(entry.models) ? entry.models.map(normalizeModelID) : [];
    }
    return out;
  },

  adapterBlock(kind) {
    return this.adapter ? this.adapter[kind] : { enabled: false, roundRobin: false, models: [] };
  },

  // commitAdapter saves the whole row. A refused save puts the page back to what
  // the store holds.
  async commitAdapter(before) {
    const body = {};
    for (const kind of Object.keys(this.adapter)) {
      const block = this.adapter[kind];
      if (!block.enabled && block.models.length === 0) {
        continue;
      }
      body[kind] = { enabled: block.enabled, roundRobin: block.roundRobin, models: block.models };
    }
    try {
      await patchSettings({ capacityAdapter: body });
    } catch (err) {
      this.adapter = before;
      toast().error(err.message);
    }
  },

  async toggleAdapter(kind, key, event) {
    const before = JSON.parse(JSON.stringify(this.adapter));
    this.adapter = Object.assign({}, this.adapter, {
      [kind]: Object.assign({}, this.adapter[kind], { [key]: event.target.checked }),
    });
    await this.commitAdapter(before);
  },

  setAdapterAdd(kind, event) {
    this.adapterAdd = Object.assign({}, this.adapterAdd, { [kind]: event.target.value });
  },

  async addAdapterModel(kind) {
    const value = normalizeModelID((this.adapterAdd[kind] || "").trim());
    if (!value || this.adapter[kind].models.indexOf(value) >= 0) {
      return;
    }
    const before = JSON.parse(JSON.stringify(this.adapter));
    this.adapter = Object.assign({}, this.adapter, {
      [kind]: Object.assign({}, this.adapter[kind], { models: this.adapter[kind].models.concat([value]) }),
    });
    this.adapterAdd = Object.assign({}, this.adapterAdd, { [kind]: "" });
    await this.commitAdapter(before);
  },

  async removeAdapterModel(kind, index) {
    const before = JSON.parse(JSON.stringify(this.adapter));
    const models = this.adapter[kind].models.slice();
    models.splice(index, 1);
    this.adapter = Object.assign({}, this.adapter, { [kind]: Object.assign({}, this.adapter[kind], { models: models }) });
    await this.commitAdapter(before);
  },

  async moveAdapterModel(kind, index, delta) {
    const models = this.adapter[kind].models.slice();
    const to = index + delta;
    if (to < 0 || to >= models.length) {
      return;
    }
    const before = JSON.parse(JSON.stringify(this.adapter));
    const moved = models.splice(index, 1)[0];
    models.splice(to, 0, moved);
    this.adapter = Object.assign({}, this.adapter, { [kind]: Object.assign({}, this.adapter[kind], { models: models }) });
    await this.commitAdapter(before);
  },

  // leaves flattens a member list into the models it reaches, following a
  // nested combo to the router's depth. A cycle is cut, and a name the model
  // list does not know is kept as a leaf so the caller can still look it up.
  leaves(models) {
    const out = [];
    const seen = {};
    const reach = (members, depth) => {
      if (depth > 3) {
        return;
      }
      for (const member of members || []) {
        const nested = member.indexOf("/") < 0 ? this.byName[member] : null;
        if (nested) {
          if (seen[member]) {
            continue;
          }
          seen[member] = true;
          reach(nested.models, depth + 1);
          continue;
        }
        out.push(member);
      }
    };
    reach(models, 1);
    return out;
  },

  // capsOf is the member's declared capabilities; a combo carries the union of
  // its own members, and a name the model list does not know is plain text
  // until it does.
  capsOf(member) {
    const combo = member.indexOf("/") < 0 ? this.byName[member] : null;
    if (combo) {
      const caps = this.comboCaps(combo);
      return caps.vision || caps.reasoning || caps.audio ? caps : null;
    }
    return this.capsBy[member] || null;
  },

  // comboCaps is the union of its members: a combo reads a picture when one of
  // them does.
  comboCaps(combo) {
    const out = { vision: false, reasoning: false, audio: false };
    for (const member of this.leaves(combo.models)) {
      const caps = this.capsBy[member];
      if (!caps) {
        continue;
      }
      out.vision = out.vision || caps.vision === true;
      out.reasoning = out.reasoning || caps.reasoning === true;
      out.audio = out.audio || caps.audio === true;
    }
    return out;
  },

  // comboLimits is the window a combo can promise: any member may answer, so
  // the smallest context and the smallest output across all of them. A nested
  // combo is followed to the router's depth, and a name the model list does not
  // know is skipped rather than guessed.
  comboLimits(combo) {
    let context = 0;
    let output = 0;
    for (const member of this.leaves(combo.models)) {
      const caps = this.capsBy[member];
      if (!caps) {
        continue;
      }
      if (caps.contextWindow > 0) {
        context = context === 0 ? caps.contextWindow : Math.min(context, caps.contextWindow);
      }
      if (caps.maxOutput > 0) {
        output = output === 0 ? caps.maxOutput : Math.min(output, caps.maxOutput);
      }
    }
    return {
      known: context > 0,
      context: context > 0 ? compactTokens(context) : "",
      output: output > 0 ? compactTokens(output) : "",
    };
  },

  async copyName(combo) {
    await copy(combo.name, null);
  },

  modelsPreview(combo) {
    return combo.models.slice(0, 3);
  },

  moreCount(combo) {
    return Math.max(0, combo.models.length - 3);
  },

  entryFor(combo) {
    const entry = this.strategies[combo.name];
    return entry && typeof entry === "object" ? entry : {};
  },

  strategyOf(combo) {
    return this.entryFor(combo).fallbackStrategy || "";
  },

  strategyName(value) {
    return strategyKeys[value] ? t(strategyKeys[value]) : value;
  },

  policyOf(combo) {
    return this.entryFor(combo).smartPolicy || "smart";
  },

  thresholdOf(combo) {
    const value = this.entryFor(combo).confidenceThreshold;
    return value ? Math.round(value * 100) : 80;
  },

  routerOf(combo) {
    return this.entryFor(combo).routerModel || "";
  },

  judgeOf(combo) {
    return this.entryFor(combo).judgeModel || "";
  },

  // The timer and the grace period are stored in milliseconds and shown in
  // seconds; an empty box means the timer is off and the grace is its default.
  firstTokenOf(combo) {
    const ms = this.entryFor(combo).firstTokenTimeoutMs;
    return ms ? String(ms / 1000) : "";
  },

  graceOf(combo) {
    const ms = this.entryFor(combo).firstTokenGraceMs;
    return typeof ms === "number" ? String(ms / 1000) : "";
  },

  hasTimer(combo) {
    return this.strategyOf(combo) !== "fusion" && (this.strategyOf(combo) !== "" || this.globalStrategy !== "fusion");
  },

  // showsTimer is whether the row has a timer to report: one is set, and the
  // combo's strategy is one that runs it.
  showsTimer(combo) {
    return this.firstTokenOf(combo) !== "" && this.hasTimer(combo);
  },

  // writeEntry merges one combo's entry and drops it when it is empty, so a
  // combo on the global default stores nothing and the selector cannot drift.
  async writeEntry(combo, patch) {
    try {
      const fresh = await api("/api/settings");
      this.strategies = fresh.comboStrategies || {};
    } catch (err) {
      toast().error(err.message);
      return false;
    }
    const next = Object.assign({}, this.strategies);
    const entry = Object.assign({}, this.entryFor(combo), patch);
    for (const key of Object.keys(entry)) {
      if (entry[key] === "" || entry[key] === null) {
        delete entry[key];
      }
    }
    if (Object.keys(entry).length === 0) {
      delete next[combo.name];
    } else {
      next[combo.name] = entry;
    }
    return this.saveStrategies(next);
  },

  async saveStrategies(next) {
    try {
      const settings = await patchSettings({ comboStrategies: next });
      this.adapter = this.adapterFrom(settings.capacityAdapter);
      this.strategies = settings.comboStrategies || {};
      this.globalStrategy = settings.routingEnabled === false ? "fallback" : (settings.comboStrategy || "fallback");
      return true;
    } catch (err) {
      toast().error(err.message);
      return false;
    }
  },

  // restore puts a control back to the stored value after a failed save: the
  // state did not change, so nothing would re-apply it.
  restore(event, value) {
    event.target.value = value;
  },

  async setStrategy(combo, event) {
    if (!(await this.writeEntry(combo, { fallbackStrategy: event.target.value }))) {
      this.restore(event, this.strategyOf(combo));
    }
  },

  async setPolicy(combo, event) {
    const value = event.target.value;
    const patch = { smartPolicy: value, sessionSticky: value !== "per-turn" };
    if (value === "smart") {
      patch.confidenceThreshold = 0.8;
    } else if (value === "custom") {
      patch.confidenceThreshold = this.thresholdOf(combo) / 100;
    }
    if (!(await this.writeEntry(combo, patch))) {
      this.restore(event, this.policyOf(combo));
    }
  },

  async setThreshold(combo, event) {
    const n = parseInt(event.target.value, 10);
    if (isNaN(n) || n < 1 || n > 100 || !(await this.writeEntry(combo, { confidenceThreshold: n / 100 }))) {
      this.restore(event, this.thresholdOf(combo));
    }
  },

  async setRouter(combo, event) {
    if (!(await this.writeEntry(combo, { routerModel: event.target.value.trim() }))) {
      this.restore(event, this.routerOf(combo));
    }
  },

  async setJudge(combo, event) {
    if (!(await this.writeEntry(combo, { judgeModel: event.target.value.trim() }))) {
      this.restore(event, this.judgeOf(combo));
    }
  },

  openCreate() {
    this.form = emptyForm();
    this.$refs.form.showModal();
    this.$nextTick(() => this.sortModels());
  },

  openEdit(combo) {
    this.form = Object.assign(emptyForm(), {
      mode: "edit", id: combo.id, was: combo.name, name: combo.name, models: combo.models.map(normalizeModelID),
      firstToken: this.firstTokenOf(combo), grace: this.graceOf(combo),
    });
    this.$refs.form.showModal();
    this.$nextTick(() => this.sortModels());
  },

  closeForm() {
    this.stopSortable();
    this.form = emptyForm();
    this.$refs.form.close();
  },

  async saveForm() {
    this.form.error = "";
    const name = this.form.name.trim();
    if (!name) {
      this.form.error = t("combos.nameRequired");
      return;
    }
    if (!/^[A-Za-z0-9_.-]+$/.test(name)) {
      this.form.error = t("combos.nameShape");
      return;
    }
    const firstToken = readSeconds(this.form.firstToken, 1, 600);
    if (firstToken === null) {
      this.form.error = t("combos.firstTokenRange");
      return;
    }
    // The grace box is hidden without a timer, so its text is not checked then:
    // a stale value in a box the reader cannot see must not block Save.
    const grace = firstToken === "" ? "" : readSeconds(this.form.grace, 0, 86400);
    if (grace === null) {
      this.form.error = t("combos.graceRange");
      return;
    }
    this.form.busy = true;
    try {
      const body = { name: name, models: this.form.models.map(normalizeModelID) };
      if (this.form.mode === "edit") {
        await api("/api/combos/" + encodeURIComponent(this.form.id), { method: "PUT", body: body });
      } else {
        await api("/api/combos", { method: "POST", body: body });
      }
      // A grace period beside no timer means nothing, so clearing the timer
      // stores neither. A combo that never had either stores nothing.
      const stored = this.entryFor({ name: this.form.was });
      if (firstToken !== "" || stored.firstTokenTimeoutMs || stored.firstTokenGraceMs !== undefined) {
        const patch = { firstTokenTimeoutMs: firstToken, firstTokenGraceMs: grace };
        if (!(await this.writeEntry({ name: name }, patch))) {
          this.form.error = t("combos.timeoutsNotSaved");
          this.form.busy = false;
          await this.load();
          return;
        }
      }
      this.closeForm();
      invalidateModelChoices();
      await this.load();
      toast().success(t("combos.saved"));
    } catch (err) {
      this.form.error = err.message;
    } finally {
      this.form.busy = false;
    }
  },

  async removeCombo(combo) {
    const yes = await ask({ title: t("combos.deleteTitle"), message: t("combos.deleteBody") + " " + combo.name, danger: true, confirm: t("common.delete") });
    if (!yes) {
      return;
    }
    try {
      await api("/api/combos/" + encodeURIComponent(combo.id), { method: "DELETE" });
      invalidateModelChoices();
      await this.load();
      toast().success(t("combos.deleted"));
    } catch (err) {
      toast().error(err.message);
    }
  },

  openSuggest() {
    this.suggest = emptySuggest();
    this.$refs.suggest.showModal();
    this.runSuggest(false);
  },

  closeSuggest() {
    this.$refs.suggest.close();
  },

  onSuggestClosed() {
    this.suggest.busy = false;
  },

  setLimit(event) {
    this.suggest.limit = event.target.value;
    this.runSuggest(false);
  },

  setWeight(key, event) {
    this.suggest.weights[key] = parseFloat(event.target.value);
  },

  weightPercent(key) {
    return Math.round(this.suggest.weights[key] * 100) + "%";
  },

  weightQuery() {
    const w = this.suggest.weights;
    return [w.reliability, w.latency, w.cost, w.quality].join(",");
  },

  async runSuggest(force) {
    const seq = ++this.suggestSeq;
    this.suggest.busy = true;
    this.suggest.error = "";
    try {
      const params = new URLSearchParams({ weights: this.weightQuery(), limit: String(this.suggest.limit) });
      if (this.suggest.prompt.trim()) {
        params.set("prompt", this.suggest.prompt.trim());
      }
      if (force) {
        params.set("force", "true");
      }
      const found = await api("/api/combos/suggest?" + params.toString());
      if (seq !== this.suggestSeq) {
        return;
      }
      this.suggest.models = found.models || [];
      this.suggest.tested = found.tested || [];
      this.suggest.summary = found.summary || {};
    } catch (err) {
      if (seq === this.suggestSeq) {
        this.suggest.error = err.message;
      }
    } finally {
      if (seq === this.suggestSeq) {
        this.suggest.busy = false;
      }
    }
  },

  excluded() {
    return this.suggest.tested.filter((r) => !r.ok);
  },

  async acceptSuggest() {
    this.suggest.error = "";
    this.suggest.busy = true;
    try {
      const created = await api("/api/combos/suggest/accept", { method: "POST", body: { name: this.suggest.name.trim(), models: this.suggest.models } });
      this.closeSuggest();
      invalidateModelChoices();
      await this.load();
      toast().success(t("combos.saved"));
      return created;
    } catch (err) {
      this.suggest.error = err.message;
    } finally {
      this.suggest.busy = false;
    }
  },

  async copyModels(combo) {
    await copy(combo.models.join("\n"));
  },

  destroy() {
    this.stopSortable();
  },
}, modelEditorMethods, formatMethods, fieldMethods));
