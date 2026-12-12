function startCompass({ periodNames, JURISDICTION, SINCE, CURRENT, GROUP_SINGULAR, GROUP_PLURAL, MAX_ANSWERS }) {
  const count = document.querySelector("#compass-count");
  const threshold = document.querySelector("#compass-threshold");
  const motionsNode = document.querySelector("#compass-motions");
  const progressNode = document.querySelector("#compass-progress");
  const resultsNode = document.querySelector("#compass-results");
  const inconclusive = document.querySelector("#compass-inconclusive");
  const inconclusiveResults = document.querySelector("#compass-inconclusive-results");
  let motions = [];
  let current = 0;
  let exhausted = false;
  const REQUIRED_ANSWERS = 20;
  const answers = new Map();
  const atLimit = () => answers.size >= MAX_ANSWERS;
  const seen = new Set();

  // The profile (filters) and run ID live in the URL; editing filters keeps
  // the same run ID, while a fresh visit without one gets a new run ID so
  // browser back/forward restores that run's answers.
  const query = new URLSearchParams(location.search);
  const newRunID = () => (crypto.randomUUID ? crypto.randomUUID().slice(0, 8) : Math.random().toString(36).slice(2, 10));
  let runID = query.get("run");
  if (!runID) {
    runID = newRunID();
    query.set("run", runID);
    history.replaceState(null, "", `${location.pathname}?${query.toString()}`);
  }
  const splitAll = (name) => query.getAll(name).flatMap((value) => value.split(",")).map((value) => value.trim()).filter(Boolean);
  const profile = {
    period: query.get("period") || "",
    limit: Math.min(Math.max(parseInt(query.get("limit"), 10) || 20, 1), 50),
    minOverlap: Math.min(Math.max(parseInt(query.get("minOverlap"), 10) || 5, 1), 50),
    categories: splitAll("categories"),
    parties: splitAll("parties")
  };

  const summaryParts = SINCE
    ? [`Moties van ${CURRENT}, sinds ${new Date(SINCE).toLocaleDateString("nl-NL", { timeZone: "Europe/Amsterdam", day: "numeric", month: "long", year: "numeric" })}`]
    : [periodNames[profile.period] || "Alle periodes"];
  const categoryCount = profile.categories.length;
  summaryParts.push(categoryCount === 0 ? "alle onderwerpen" : `${categoryCount} ${categoryCount === 1 ? "onderwerp" : "onderwerpen"}`);
  if (profile.parties.length > 0) summaryParts.push(`${profile.parties.length} ${GROUP_PLURAL} vergeleken`);
  document.querySelector("#compass-profile-summary").textContent = summaryParts.join(" · ");
  const editProfile = document.querySelector("#compass-edit-profile");
  if (editProfile) editProfile.setAttribute("href", `${editProfile.getAttribute("href")}${location.search}`);

  const STORAGE_KEY = `stemwijzer-state-v1:${JURISDICTION}:${runID}`;
  const saveState = () => {
    try {
      sessionStorage.setItem(STORAGE_KEY, JSON.stringify({
        answers: Array.from(answers.entries()),
        seen: Array.from(seen),
        motions: motions.filter((motion) => seen.has(motion.motionKey) || answers.has(motion.motionKey))
      }));
    } catch { /* private mode or full storage: continue without persistence */ }
  };
  const restoreState = () => {
    try {
      const raw = sessionStorage.getItem(STORAGE_KEY);
      if (!raw) return;
      const payload = JSON.parse(raw);
      (payload.answers || []).forEach(([motionKey, answer]) => answers.set(motionKey, answer));
      (payload.seen || []).forEach((motionKey) => seen.add(motionKey));
      motions = payload.motions || [];
    } catch { /* corrupt state: start fresh */ }
  };

  const label = (value) => value || "";
  const formatTitle = (value) => {
    const cleaned = String(value || "")
      .replace(/^(nader )?(gewijzigde )?motie van (het lid|de leden) .*? over /i, "")
      .replace(/\s*\(t\.v\.v\.[^)]*\)\s*$/i, "")
      .trim();
    return cleaned.charAt(0).toUpperCase() + cleaned.slice(1);
  };
  const VERBS = "verzoekt|vraagt|draagt|roept|geeft|verzoeken|vragen|dragen|roepen|geven";
  const ASK_VERB = new RegExp(`^\\s*(${VERBS})\\b`, "i");
  const isAsk = (bullet) => ASK_VERB.test(bullet);
  const VERB_CHOICE = new RegExp(`^\\s*(?:${VERBS})\\b[^/]{0,60}\\/\\s*(?=(?:${VERBS})\\b)`, "i");
  const CLOSING = { draagt: "op", roept: "op", geeft: "opdracht", dragen: "op", roepen: "op", geven: "opdracht" };

  const ADDRESSEE = /^(de (?:demissionaire )?regering|het (?:demissionaire )?kabinet|de minister-president|de premier|de ministers?|de staatssecretaris(?:sen)?|het presidium|de voorzitter|de griffier|de kamer|het college(?: van (?:burgemeester en wethouders|b\s*(?:&|en)\s*w|gedeputeerde staten|gs|dijkgraaf en (?:hoog)?heemraden|d\s*(?:&|en)\s*h))?|de burgemeester|de (?:gemeente)?raad|de wethouders?|de griffie|gedeputeerde staten|gs|de gedeputeerden?|(?:provinciale )?staten|de commissaris van de koning|het (?:dagelijks|algemeen) bestuur|de dijkgraaf|de verenigde vergadering|de vv)\b/i;
  const PORTFOLIO = /^ (?:van|voor) (?:de |het )?[A-Z][^\s,]*(?:(?:,| en| van| voor)? (?:de |het )?[A-Z][^\s,]*)*/;
  const LINKING = /^,?\s*(?:(?:tevens|voorts|daarnaast|eveneens|bovendien|verder|ook|ten slotte|tot slot|daarbij)\s+)*(?:om\s+)?/i;
  const tidy = (text) => text.replace(/\s*\(\s*\)/g, "").replace(/\s+/g, " ").replace(/[\s;,.:]+$/, "").trim();
  const parseAsk = (bullet) => {
    let rest = bullet.trim().replace(VERB_CHOICE, "");
    const verb = (rest.match(ASK_VERB) || ["", ""])[1].toLowerCase();
    rest = rest.replace(ASK_VERB, "").trimStart();
    let addressee = "";
    const who = rest.match(ADDRESSEE);
    if (who) {
      addressee = who[0].toLowerCase()
        .replace("kamer", "Kamer")
        .replace(/\bb\s*(?:&|en)\s*w$/, "B&W")
        .replace(/\bd\s*(?:&|en)\s*h$/, "D&H")
        .replace(/\bgs$/, "GS")
        .replace(/\bvv$/, "VV")
        .replace(/(gedeputeerde|provinciale) staten/, (name) => name.replace(/\b\w/g, (letter) => letter.toUpperCase()))
        .replace("van de koning", "van de Koning");
      rest = rest.slice(who[0].length);
      const portfolio = /minister|staatssecretaris|voorzitter/.test(addressee) && rest.match(PORTFOLIO);
      if (portfolio) {
        addressee += portfolio[0];
        rest = rest.slice(portfolio[0].length);
      }
    }
    const closing = CLOSING[verb];
    if (closing) {
      const tail = rest.match(who
        ? new RegExp(`^\\s*${closing}\\b`, "i")
        : new RegExp(`^(.{1,60}?)\\s+${closing}\\b`, "i"));
      if (tail) {
        if (!who) addressee = tail[1].trim();
        rest = rest.slice(tail[0].length);
      }
    }
    rest = tidy(rest.replace(LINKING, ""));
    const parts = rest.split(/\s*;\s*(?:en\s+)?|,\s+en\s+/).map((part) => tidy(part.replace(LINKING, ""))).filter(Boolean);
    const items = parts.length > 1 && parts.every((part) => /\bte\s/.test(part)) ? parts : [rest];
    return { addressee, items };
  };
  const isReporting = (item) => /\b(kamer|raad|staten|vv|bestuur|hierover|daarover)\b/i.test(item)
    && /\bte (informeren|rapporteren|sturen|delen)\b|op de hoogte te (houden|brengen)/i.test(item)
    && (item.match(/\bte\s/g) || []).length === 1;
  const contentWords = (text) => new Set(text.toLowerCase().match(/[\p{L}\d-]{4,}/gu) || []);
  const repeatsHeadline = (headline, asks) => {
    const items = asks.flatMap((ask) => ask.items);
    if (items.slice(1).some((item) => !isReporting(item))) return false;
    const headlineWords = contentWords(headline);
    const askWords = contentWords(items[0]);
    const covered = [...headlineWords].filter((word) => askWords.has(word)).length;
    return headlineWords.size > 0 && covered / headlineWords.size >= 0.9 && items[0].length <= headline.length * 1.3;
  };
  const groupAsks = (requests) => requests.map(parseAsk).reduce((groups, ask) => {
    const last = groups[groups.length - 1];
    if (last && (!ask.addressee || last.addressee.toLowerCase() === ask.addressee.toLowerCase())) {
      last.items.push(...ask.items);
    } else {
      groups.push(ask);
    }
    return groups;
  }, []);
  const formatDate = (value) => value
    ? new Date(value).toLocaleDateString("nl-NL", { timeZone: "Europe/Amsterdam", day: "numeric", month: "long", year: "numeric" })
    : "";
  const escapeHTML = (value) => String(value ?? "").replace(/[&<>"']/g, (character) => ({
    "&": "&amp;",
    "<": "&lt;",
    ">": "&gt;",
    "\"": "&quot;",
    "'": "&#39;"
  })[character]);

  const fetchMotions = async (excludeKeys) => {
    const params = new URLSearchParams();
    params.set("jurisdiction", JURISDICTION);
    if (profile.period) params.set("period", profile.period);
    params.set("limit", String(profile.limit));
    if (profile.categories.length > 0) params.set("categories", profile.categories.join(","));
    if (profile.parties.length > 0) params.set("parties", profile.parties.join(","));
    if (excludeKeys && excludeKeys.length > 0) params.set("exclude", excludeKeys.join(","));
    const response = await fetch(`/api/voting-compass/motions?${params.toString()}`);
    if (!response.ok) throw new Error("failed to load motions");
    const data = await response.json();
    return data.motions || [];
  };

  // Loading keeps everything the user already saw or answered (possibly
  // restored from a previous visit) and only fills the remaining queue.
  const loadMotions = async () => {
    const kept = motions.filter((motion) => seen.has(motion.motionKey) || answers.has(motion.motionKey));
    const known = new Set(kept.map((motion) => motion.motionKey));
    const fresh = (atLimit() ? [] : await fetchMotions(kept.map((motion) => motion.motionKey)))
      .filter((motion) => !known.has(motion.motionKey));
    exhausted = fresh.length < profile.limit;
    motions = kept.concat(fresh);
    current = kept.length;
    renderCurrent();
    renderResults();
    if (fresh.length > 0 && window.matchMedia("(max-width: 720px)").matches) {
      document.querySelector(".compass-stage")?.scrollIntoView({ block: "start" });
    }
  };

  // The next batch is fetched in the background a few stellingen before
  // the queue runs out, so answering never stops at a "load more" wall.
  const PREFETCH_AHEAD = 5;
  let loadingMore = null;
  const loadMore = () => {
    if (!loadingMore) {
      loadingMore = fetchMotions(motions.map((motion) => motion.motionKey))
        .then((batch) => {
          // Checked on arrival: a reset may have replaced the queue meanwhile.
          const known = new Set(motions.map((motion) => motion.motionKey));
          const fresh = batch.filter((motion) => !known.has(motion.motionKey));
          exhausted = batch.length < profile.limit;
          const waiting = current >= motions.length;
          motions = motions.concat(fresh);
          if (waiting) renderCurrent();
          renderResults();
        })
        .finally(() => {
          loadingMore = null;
        });
    }
    return loadingMore;
  };

  const renderCurrent = () => {
    if (!atLimit() && !exhausted && motions.length > 0 && motions.length - current <= PREFETCH_AHEAD) {
      loadMore().catch(() => { /* the done card offers a retry */ });
    }

    if (motions.length === 0) {
      motionsNode.innerHTML = `<p class="muted">Geen moties met stemuitslag gevonden voor deze selectie.</p>`;
      return;
    }

    if (atLimit() && !seen.has(motions[current]?.motionKey)) {
      motionsNode.innerHTML = `
        <article class="compass-motion compass-done">
          <h2>U heeft het maximum van ${MAX_ANSWERS} antwoorden bereikt.</h2>
          <p>U kunt nu uw resultaat bekijken of uw antwoorden aanpassen.</p>
          <button type="button" class="btn btn-secondary" id="compass-back">← Vorige stelling</button>
        </article>`;
      motionsNode.querySelector("#compass-back").addEventListener("click", () => {
        current = Math.max(0, current - 1);
        renderCurrent();
      });
      return;
    }

    if (current >= motions.length) {
      // One set of choices: see the result, keep going, or go back.
      const missing = missingAnswers();
      motionsNode.innerHTML = `
        <article class="compass-motion compass-done">
          <p class="eyebrow">${exhausted ? "Klaar" : "Even geduld"}</p>
          <h2>${exhausted ? "Er zijn geen stellingen meer met uw keuzes." : "Nieuwe stellingen worden geladen…"}</h2>
          <p>${missing > 0
            ? `U heeft nog ${missing} ${missing === 1 ? "antwoord" : "antwoorden"} nodig voor een resultaat.${exhausted ? ` Kies bij ‘Filters aanpassen’ ${SINCE ? "meer onderwerpen" : "een andere periode of meer onderwerpen"} om nieuwe stellingen te krijgen.` : ""}`
            : "U heeft genoeg antwoorden voor een resultaat."}</p>
          <div class="compass-done-actions">
            ${exhausted ? "" : `<button type="button" id="compass-more" class="btn btn-secondary">Meer stellingen</button>`}
            <button type="button" id="compass-back" class="btn btn-secondary">← Vorige</button>
          </div>
        </article>
      `;
      const more = motionsNode.querySelector("#compass-more");
      if (more) {
        more.addEventListener("click", () => {
          more.disabled = true;
          loadMore().catch(() => {
            more.disabled = false;
          });
        });
      }
      motionsNode.querySelector("#compass-back").addEventListener("click", () => {
        current = motions.length - 1;
        renderCurrent();
      });
      return;
    }

    const motion = motions[current];
    const chosen = answers.get(motion.motionKey);
    const isSkipped = !chosen && seen.has(motion.motionKey);
    const hasChoice = chosen !== undefined || isSkipped;
    const bullets = motion.bulletPoints || [];
    const requests = bullets.filter(isAsk);
    const asks = requests.length > 0 ? groupAsks(requests) : [{ addressee: null, items: bullets.map(tidy) }];
    const askLabel = (addressee) => addressee === null ? "" : addressee
      ? `<p class="compass-ask-label">De motie vraagt ${escapeHTML(addressee)} om:</p>`
      : `<p class="compass-ask-label">De motie vraagt:</p>`;
    const proposed = formatDate(motion.proposedAt);
    const statement = formatTitle(motion.subject);
    const showAsks = requests.length === 0 || !statement || !repeatsHeadline(statement, asks);
    const dossier = motion.title && statement && formatTitle(motion.title) !== statement ? motion.title : "";
    motionsNode.innerHTML = `
      <article class="compass-motion" data-motion-key="${escapeHTML(motion.motionKey)}">
        <p class="compass-back"${current === 0 ? " hidden" : ""}><button type="button" class="link-button" data-step="-1">← Vorige stelling</button></p>
        <div class="compass-question">
          <p class="eyebrow">Stelling ${current + 1}${proposed ? ` · ${escapeHTML(proposed)}` : ""}</p>
          <h2>${escapeHTML(statement || label(motion.title) || motion.motionKey)}</h2>
          ${showAsks ? `<div class="compass-asks">
            ${asks.map((ask) => `
              ${askLabel(ask.addressee)}
              <ul class="compass-bullets">
                ${ask.items.map((item, index) => `<li${index > 0 && isReporting(item) ? ' class="is-reporting"' : ""}>${escapeHTML(item)}</li>`).join("")}
              </ul>
            `).join("")}
          </div>` : ""}
          <details class="compass-context">
            <summary>Achtergrond en volledige tekst</summary>
            <div class="compass-context-body">
              ${dossier ? `<p class="compass-dossier-full"><strong>Onderwerp:</strong> ${escapeHTML(dossier)}</p>` : ""}
              ${bullets.length > 0 ? `<ul class="compass-fulltext">
                ${bullets.map((bullet) => `<li${isAsk(bullet) ? ' class="is-verzoek"' : ""}>${escapeHTML(bullet)}</li>`).join("")}
              </ul>` : ""}
              <p class="compass-meta">
                <a href="/moties/${encodeURIComponent(motion.motionKey)}" target="_blank" rel="noopener">Over deze motie <span aria-hidden="true">↗</span><span class="visually-hidden"> (opent in nieuw tabblad)</span></a>
                ${motion.documentUrl ? `<a href="${escapeHTML(motion.documentUrl.replace(/\.xml$/, ".html"))}" target="_blank" rel="noopener">Officiële tekst <span aria-hidden="true">↗</span><span class="visually-hidden"> (opent in nieuw tabblad)</span></a>` : ""}
              </p>
            </div>
          </details>
        </div>
        <div class="compass-actions">
          <div class="compass-choices" role="group" aria-label="Uw stem">
            <button type="button" class="choice choice-for${chosen === "FOR" ? " active" : ""}" data-answer="FOR" aria-pressed="${chosen === "FOR"}">Vóór</button>
            <button type="button" class="choice choice-against${chosen === "AGAINST" ? " active" : ""}" data-answer="AGAINST" aria-pressed="${chosen === "AGAINST"}">Tegen</button>
            <button type="button" class="choice choice-skip${isSkipped ? " active" : ""}" data-answer="SKIP" title="Telt niet mee voor uw resultaat" aria-pressed="${isSkipped}">Overslaan</button>
          </div>
          <button type="button" class="btn compass-next" data-step="1" ${hasChoice ? "" : "disabled"}>Volgende →</button>
        </div>
      </article>
    `;

    motionsNode.querySelectorAll("[data-answer]").forEach((button) => {
      button.addEventListener("click", () => {
        const answer = button.dataset.answer;
        if (answer !== "SKIP" && atLimit() && !answers.has(motion.motionKey)) {
          shareStatus.textContent = `U heeft al ${MAX_ANSWERS} antwoorden. Kies eerst ‘Overslaan’ bij een andere stelling.`;
          return;
        }
        if (answer === "SKIP") {
          answers.delete(motion.motionKey);
        } else {
          answers.set(motion.motionKey, answer);
        }
        seen.add(motion.motionKey);
        motionsNode.querySelectorAll("[data-answer]").forEach((candidate) => {
          candidate.classList.remove("active");
          candidate.setAttribute("aria-pressed", "false");
        });
        button.classList.add("active");
        button.setAttribute("aria-pressed", "true");

        const nextButton = motionsNode.querySelector('[data-step="1"]');
        if (nextButton) {
          nextButton.disabled = false;
          nextButton.textContent = atLimit() ? "Afronden →" : "Volgende →";
        }

        saveState();
        renderResults();
      });
    });

    motionsNode.querySelectorAll("[data-step]").forEach((button) => {
      button.addEventListener("click", () => {
        const step = Number(button.dataset.step);
        current = Math.max(0, current + step);
        renderCurrent();
        const sameSpot = motionsNode.querySelector(`[data-step="${step}"]:not(:disabled)`) || motionsNode.querySelector("[data-answer]");
        if (sameSpot) sameSpot.focus({ preventScroll: true });
      });
    });
  };

  const share = document.querySelector("#compass-share");
  const shareStatus = document.querySelector("#compass-share-status");

  // A saved result ends the run: the next visit, or coming back with the
  // back button, starts a fresh stemwijzer instead of continuing this one.
  let saved = false;
  const saveResult = async () => {
    if (share.disabled) return;
    share.disabled = true;
    shareStatus.textContent = "Opslaan…";
    try {
      const response = await fetch("/api/compass-sessions", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          jurisdiction: JURISDICTION,
          answers: Array.from(answers, ([motionKey, answer]) => ({ motionKey, answer })),
          minOverlap: profile.minOverlap
        })
      });
      if (!response.ok) throw new Error("failed to save session");
      const data = await response.json();
      compassHistory.remember({ key: data.sessionKey, at: new Date().toISOString(), answers: answers.size });
      saved = true;
      try { sessionStorage.removeItem(STORAGE_KEY); } catch { /* nothing to clear */ }
      window.location.href = data.url;
    } catch {
      share.disabled = false;
      shareStatus.textContent = "Opslaan is niet gelukt.";
    }
  };
  share.addEventListener("click", saveResult);

  // With no more stellingen to load, the target is what can still be
  // answered: skipped stellingen do not count toward it.
  const missingAnswers = () => {
    const stillOpen = motions.filter((motion) => !seen.has(motion.motionKey) && !answers.has(motion.motionKey)).length;
    const requiredAnswers = exhausted ? Math.max(1, Math.min(REQUIRED_ANSWERS, answers.size + stillOpen)) : REQUIRED_ANSWERS;
    return Math.max(0, requiredAnswers - answers.size);
  };

  const renderResults = () => {
    const missing = missingAnswers();
    // Progress toward the answers needed to share, updated on every answer
    // together with the label under it, so the two never disagree.
    progressNode.style.width = `${(answers.size / (answers.size + missing || 1)) * 100}%`;
    count.textContent = missing > 0
      ? `${answers.size} van ${answers.size + missing} antwoorden`
      : `${answers.size} antwoorden, genoeg voor een resultaat`;
    share.disabled = missing > 0 || answers.size > MAX_ANSWERS;
    shareStatus.textContent = answers.size > MAX_ANSWERS
      ? `Kies ‘Overslaan’ bij ${answers.size - MAX_ANSWERS} stellingen om uw resultaat te bewaren.`
      : "";
    const overlapThreshold = Math.max(1, Math.min(profile.minOverlap, answers.size || 1));
    threshold.textContent = answers.size > 0
      ? `Alleen ${GROUP_PLURAL} met minstens ${overlapThreshold} ${overlapThreshold === 1 ? "gedeelde motie" : "gedeelde moties"}.`
      : "";
    const scores = new Map();
    for (const motion of motions) {
      const answer = answers.get(motion.motionKey);
      if (!answer) continue;
      for (const position of motion.positions || []) {
        if (!position.partySourceId) continue;
        const score = scores.get(position.partySourceId) || { party: position.partyName, same: 0, overlap: 0 };
        score.overlap += 1;
        if (position.position === answer) score.same += 1;
        scores.set(position.partySourceId, score);
      }
    }

    const scoredRows = Array.from(scores.values())
      .filter((score) => score.overlap > 0)
      .sort((a, b) => (b.same / b.overlap) - (a.same / a.overlap) || b.overlap - a.overlap || a.party.localeCompare(b.party))

    const rows = scoredRows
      .filter((score) => score.overlap >= overlapThreshold)
      .slice(0, 20);

    const inconclusiveRows = scoredRows
      .filter((score) => score.overlap < overlapThreshold)
      .sort((a, b) => b.overlap - a.overlap || a.party.localeCompare(b.party));

    if (rows.length === 0) {
      resultsNode.innerHTML = `<tr><td colspan="3">${answers.size === 0 ? `Hier verschijnen ${GROUP_PLURAL} zodra u een stelling beantwoordt.` : `Nog geen ${GROUP_SINGULAR} heeft over genoeg van uw stellingen gestemd.`}</td></tr>`;
    } else {
      // A short bar next to each percentage makes the ranking scannable, and
      // reuses the voor/tegen bar language from the rest of the site.
      resultsNode.innerHTML = rows.map((score) => {
        const match = (score.same / score.overlap) * 100;
        return `<tr>
          <td>${escapeHTML(score.party)}</td>
          <td class="num">
            <span class="match">
              <span class="match-track"><span style="width: ${match.toFixed(1)}%"></span></span>
              ${Math.round(match)}%
            </span>
          </td>
          <td class="num muted" title="${score.same} van de ${score.overlap} keer hetzelfde gestemd als u">${score.same}/${score.overlap}</td>
        </tr>`;
      }).join("");
    }

    inconclusive.hidden = inconclusiveRows.length === 0;
    inconclusiveResults.innerHTML = inconclusiveRows.map((score) => `
      <tr><td>${escapeHTML(score.party)}</td><td class="num muted" title="${score.same} van de ${score.overlap} keer hetzelfde gestemd als u">${score.same}/${score.overlap}</td></tr>
    `).join("");
  };

  const resetCompass = () => {
    try { sessionStorage.removeItem(STORAGE_KEY); } catch { /* nothing to clear */ }
    saved = false;
    answers.clear();
    seen.clear();
    motions = [];
    current = 0;
    loadMotions().catch(() => {
      motionsNode.innerHTML = `<p class="muted">Moties laden is niet gelukt.</p>`;
    });
  };
  document.querySelector("#compass-reset").addEventListener("click", () => {
    if (answers.size > 0 && !window.confirm(`Opnieuw beginnen? Uw ${answers.size} ${answers.size === 1 ? "antwoord wordt" : "antwoorden worden"} gewist.`)) return;
    resetCompass();
  });

  // The back/forward cache restores this page with the saved run still in
  // memory, so it is cleared here too.
  window.addEventListener("pageshow", (event) => {
    if (event.persisted && saved) resetCompass();
  });

  restoreState();
  loadMotions().catch(() => {
    motionsNode.innerHTML = `<p class="muted">Moties laden is niet gelukt.</p>`;
  });
}
