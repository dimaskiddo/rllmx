// The circuit-breaker card of a provider page: which of this provider's models
// are sitting out a failure, and a reset for an admin who knows better.
import { api } from "/static/js/ui/api.js";
import { t } from "/static/js/ui/i18n.js";
import { toast } from "/static/js/ui/toast.js";
import { span } from "./provider-status.js";

// breakerEvery is how often the list is read while the tab is visible. A
// breaker's wait is a minute, so a slower read would miss a whole cycle.
const breakerEvery = 10000;

export const breakerMethods = {
  // loadBreakers reads the models this provider has open or waiting for a trial.
  // A failed read leaves the last list: the card is information, not a gate.
  async loadBreakers() {
    try {
      const out = await api("/api/health/breakers");
      const own = (out.breakers || []).filter((b) => b.provider === this.id);
      this.breakers.items = own;
      this.breakers.byModel = Object.fromEntries(own.map((b) => [b.model, b]));
    } catch {
      // The card is information: the last list stays on screen.
    }
  },

  startBreakerTimer() {
    if (this.gone || this.breakerTimer || document.hidden) {
      return;
    }
    this.breakerTimer = setInterval(() => this.loadBreakers(), breakerEvery);
  },

  stopBreakerTimer() {
    if (this.breakerTimer) {
      clearInterval(this.breakerTimer);
      this.breakerTimer = null;
    }
  },

  breakerState(model) {
    const b = this.breakers.byModel[model];
    return b ? b.state : "";
  },

  breakerLabel(b) {
    return b.state === "half-open" ? t("breaker.halfOpen") : t("breaker.open");
  },

  breakerWait(b) {
    return b.state === "half-open" ? "" : t("breaker.retry") + " " + span(b.retryAfterSec * 1000);
  },

  resetBreaker(b) {
    return this.run("breaker:" + b.model, async () => {
      try {
        const out = await api("/api/health/breakers/reset", { method: "POST", body: { provider: b.provider, model: b.model } });
        toast().success(out.cleared ? t("breaker.resetDone") : t("breaker.resetNothing"));
        await this.loadBreakers();
      } catch (err) {
        toast().error(err.message);
      }
    });
  },
};
