// Settings: login, single sign-on and routing. Every card writes only its own
// keys, and a write answers the merged view the card is drawn from.
import { api, patchSettings } from "/static/js/ui/api.js";
import { t } from "/static/js/ui/i18n.js";
import { toast } from "/static/js/ui/toast.js";
import { formatMethods } from "/static/js/ui/format.js";
import { clampInt, fieldMethods, setPath } from "/static/js/ui/fields.js";

const modes = ["password", "oidc", "saml", "sso", "both"];
// The names a cache rule may use, mirrored from the server, which checks them
// again on every save.
const cacheRoutes = ["chat", "messages", "responses", "gemini", "ollama"];
const cacheExcludes = ["tools", "nonzero-temperature", "attachments", "tool-results", "thinking"];
const cacheModes = ["off", "exact", "semantic"];
const maxCachePolicies = 32;

function policyRow(p) {
  return {
    route: p.route || "",
    model: p.model || "",
    mode: p.mode || "exact",
    threshold: p.threshold ? String(p.threshold) : "",
    ttlSeconds: p.ttlSeconds ? String(p.ttlSeconds) : "",
    exclude: Array.isArray(p.exclude) ? p.exclude.slice() : [],
  };
}

// cacheForm reads the stored setting into what the card edits.
function cacheForm(rc) {
  const sem = rc && rc.semantic ? rc.semantic : {};
  return {
    enabled: rc && rc.enabled === true,
    ttlSeconds: String((rc && rc.ttlSeconds) || 3600),
    maxEntryKb: String((rc && rc.maxEntryKb) || 512),
    semEnabled: sem.enabled !== false,
    semModel: sem.embeddingModel || "",
    semThreshold: String(sem.threshold || 0.92),
    policies: rc && Array.isArray(rc.policies) ? rc.policies.map(policyRow) : [],
  };
}

window.Alpine.data("settingsPage", () => Object.assign({
  loading: true,
  error: "",
  busy: false,
  settings: {},
  form: {
    requireLogin: true,
    authMode: "password",
    ssoType: "oidc",
    oidcIssuerUrl: "",
    oidcClientId: "",
    oidcScopes: "openid profile email",
    oidcLoginLabel: "Sign in with OIDC",
    samlEntryPoint: "",
    samlIssuer: "",
    samlCert: "",
    samlIdpEntityId: "",
    samlLoginLabel: "Sign in with SAML SSO",
    samlAttributeEmail: "email",
    samlAttributeName: "name",
    fallbackStrategy: "fill-first",
    routingEnabled: true,
    stickyRoundRobinLimit: 3,
    comboStrategy: "fallback",
    comboStickyRoundRobinLimit: 1,
    strictTranslationEnabled: false,
    toolLoopMode: "nudge",
  },
  cache: cacheForm({}),
  cacheRoutes,
  cacheExcludes,
  cacheModes,
  maxCachePolicies,
  secret: { oidcClientSecret: "" },
  fieldError: "",

  init() {
    this.load();
  },

  // load shows "Loading" only the first time, so a re-read after a save swaps
  // the data under the page instead of blanking it.
  async load() {
    this.error = "";
    try {
      this.apply(await api("/api/settings"));
    } catch (err) {
      this.error = err.message;
    } finally {
      this.loading = false;
    }
  },

  apply(view) {
    this.settings = view;
    this.cache = cacheForm(view.responseCache);
    for (const key of Object.keys(this.form)) {
      if (view[key] !== undefined) {
        this.form[key] = view[key];
      }
    }
  },


  setBool(path, event) {
    setPath(this, path, event.target.checked);
  },

  setMode(value) {
    this.form.authMode = value;
  },

  setType(value) {
    this.form.ssoType = value;
  },

  modeOptions() {
    return modes;
  },

  modeName(value) {
    return t("settings.mode" + value.charAt(0).toUpperCase() + value.slice(1));
  },

  async patch(body, done) {
    this.busy = true;
    this.fieldError = "";
    try {
      this.apply(await patchSettings(body));
      toast().success(t(done));
      return true;
    } catch (err) {
      this.fieldError = err.message;
      return false;
    } finally {
      this.busy = false;
    }
  },

  savedSecurity() {
    return this.patch({ requireLogin: this.form.requireLogin }, "settings.savedSecurity");
  },

  oidcAnswered(hasSecret) {
    const ssoOnly = this.form.authMode !== "password";
    if (!ssoOnly || this.settings.oidcConfigured === true) {
      return true;
    }
    return hasSecret && this.form.oidcIssuerUrl.trim() !== "" && this.form.oidcClientId.trim() !== "";
  },

  savedOIDC() {
    const secret = this.secret.oidcClientSecret;
    if (!this.oidcAnswered(secret !== "")) {
      this.fieldError = t("settings.oidcNeedsSecret");
      return;
    }
    const body = {
      authMode: this.form.authMode,
      ssoType: "oidc",
      oidcIssuerUrl: this.form.oidcIssuerUrl.trim(),
      oidcClientId: this.form.oidcClientId.trim(),
      oidcScopes: this.form.oidcScopes.trim(),
      oidcLoginLabel: this.form.oidcLoginLabel.trim(),
    };
    if (secret !== "") {
      body.oidcClientSecret = secret;
    }
    this.patch(body, "settings.savedSSO").then((ok) => {
      if (ok) {
        this.secret.oidcClientSecret = "";
      }
    });
  },

  savedSAML() {
    this.patch({
      authMode: this.form.authMode,
      ssoType: "saml",
      samlEntryPoint: this.form.samlEntryPoint.trim(),
      samlIssuer: this.form.samlIssuer.trim(),
      samlCert: this.form.samlCert.trim(),
      samlIdpEntityId: this.form.samlIdpEntityId.trim(),
      samlLoginLabel: this.form.samlLoginLabel.trim(),
      samlAttributeEmail: this.form.samlAttributeEmail.trim(),
      samlAttributeName: this.form.samlAttributeName.trim(),
    }, "settings.savedSSO");
  },

  savedRouting() {
    const body = {
      routingEnabled: this.form.routingEnabled === true,
      strictTranslationEnabled: this.form.strictTranslationEnabled === true,
      toolLoopMode: ["nudge", "block"].includes(this.form.toolLoopMode) ? this.form.toolLoopMode : "off",
    };
    // The four global strategy keys are refused while the switch is off; their
    // stored values stay as they are.
    if (body.routingEnabled) {
      body.fallbackStrategy = this.form.fallbackStrategy;
      body.comboStrategy = this.form.comboStrategy;
      const sticky = clampInt(this.form.stickyRoundRobinLimit, 1, 100);
      if (sticky !== null) {
        body.stickyRoundRobinLimit = sticky;
      }
      const comboSticky = clampInt(this.form.comboStickyRoundRobinLimit, 1, 1000);
      if (comboSticky !== null) {
        body.comboStickyRoundRobinLimit = comboSticky;
      }
    }
    this.patch(body, "settings.savedRouting");
  },

  setCache(path, event) {
    setPath(this.cache, path, event.target.value);
  },

  setCacheBool(path, event) {
    setPath(this.cache, path, event.target.checked);
  },

  addPolicy() {
    this.cache.policies.push(policyRow({}));
  },

  removePolicy(index) {
    this.cache.policies.splice(index, 1);
  },

  setPolicy(index, field, event) {
    this.cache.policies[index][field] = event.target.value;
  },

  hasExclude(index, kind) {
    return this.cache.policies[index].exclude.indexOf(kind) >= 0;
  },

  toggleExclude(index, kind, event) {
    const list = this.cache.policies[index].exclude;
    const at = list.indexOf(kind);
    if (event.target.checked && at < 0) {
      list.push(kind);
    } else if (!event.target.checked && at >= 0) {
      list.splice(at, 1);
    }
  },

  // cacheBody builds the whole setting a write sends: a write that turns the
  // cache on replaces the object, so every field travels with the switch. It
  // answers null when a number on the card is out of range.
  cacheBody(enabled) {
    const c = this.cache;
    const ttl = clampInt(c.ttlSeconds, 1, 604800);
    const kb = clampInt(c.maxEntryKb, 1, 4096);
    const threshold = parseFloat(c.semThreshold);
    if (ttl === null || kb === null || isNaN(threshold) || threshold < 0.8 || threshold > 0.99) {
      return null;
    }
    const policies = [];
    for (const row of c.policies) {
      const p = { mode: row.mode };
      if (row.route) {
        p.route = row.route;
      }
      if (row.model.trim()) {
        p.model = row.model.trim();
      }
      if (row.threshold !== "") {
        const th = parseFloat(row.threshold);
        if (isNaN(th) || th < 0.8 || th > 0.99) {
          return null;
        }
        p.threshold = th;
      }
      if (row.ttlSeconds !== "") {
        const secs = clampInt(row.ttlSeconds, 1, 604800);
        if (secs === null) {
          return null;
        }
        p.ttlSeconds = secs;
      }
      if (row.exclude.length > 0) {
        p.exclude = row.exclude.slice();
      }
      policies.push(p);
    }
    const semantic = { enabled: c.semEnabled, threshold };
    if (c.semModel.trim()) {
      semantic.embeddingModel = c.semModel.trim();
    }
    return { enabled: enabled === true, ttlSeconds: ttl, maxEntryKb: kb, semantic, policies };
  },

  savedCache() {
    const body = this.cacheBody(this.cache.enabled);
    if (body === null) {
      this.fieldError = t("settings.cacheNumbers");
      return;
    }
    return this.patch({ responseCache: body }, "settings.savedCache");
  },

  // setCacheEnabled stores the master switch at once, so the off state does not
  // wait on the Save button its card disables. On sends the whole object because
  // the server replaces it; off sends only the switch and keeps the stored
  // fields.
  async setCacheEnabled(event) {
    const box = event.target;
    const on = box.checked === true;
    let body = { enabled: false };
    if (on) {
      body = this.cacheBody(true);
      if (body === null) {
        box.checked = false;
        this.fieldError = t("settings.cacheNumbers");
        return;
      }
    }
    this.cache.enabled = on;
    if (!(await this.patch({ responseCache: body }, "settings.savedCache"))) {
      this.cache.enabled = !on;
      box.checked = !on;
    }
  },

  ssoType() {
    return this.form.ssoType;
  },

  redirectURI() {
    return location.origin + "/api/auth/oidc/callback";
  },

  acsURI() {
    return location.origin + "/api/auth/saml/acs";
  },

  metadataURI() {
    return location.origin + "/api/auth/saml/metadata";
  },

}, formatMethods, fieldMethods));
