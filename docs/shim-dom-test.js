#!/usr/bin/env node
/*
 * DOM integration test for the claim overlay.
 *
 * The Go tests cover the API and a hand-rolled Node harness covers the shim's
 * decision paths — but neither exercises the shim against *real* HTML parsing and
 * *real* CSS selector semantics. That gap hid a live bug once already: matching on
 * a href's escaped source form instead of the value getAttribute returns works on
 * 96 of 103 cards and fails silently on the other seven.
 *
 * Run with jsdom available:
 *
 *   npm install --no-save jsdom
 *   node docs/shim-dom-test.js
 *
 * jsdom lives outside the repo on purpose: this is a review-time check, not a
 * dependency of the service. If jsdom is absent the script says so and exits 0,
 * so it can sit in a docs directory without breaking anything that globs it.
 */
"use strict";

const fs = require("fs");
const path = require("path");
const vm = require("vm");

let JSDOM;
try {
  ({ JSDOM } = require("jsdom"));
} catch (e) {
  console.log("jsdom not installed; skipping DOM integration test.");
  console.log("  npm install --no-save jsdom && node docs/shim-dom-test.js");
  process.exit(0);
}

const SHIM_PATH = path.join(__dirname, "..", "internal", "web", "client", "shim.js");
const SHIM = fs.readFileSync(SHIM_PATH, "utf8");

const ORIGIN = "https://outpost-storage.lmorchard.com";
const PAGE_URL = "https://wishlist.lmorchard.com/";
const TOKEN_KEY = "outpost_storage_token";

// URLs whose href is HTML-escaped in source, exactly as a template emits them.
const ITEMS = [
  { id: "id-amp", url: "https://www.aliexpress.us/item/x.html?spm=a2&b=3&c=4" },
  { id: "id-plain", url: "https://www.amazon.com/dp/B01MG49ZQ5" },
  { id: "id-frag", url: "https://sevensisterspdx.com/#bowl" },
];
const RAW = {
  "id-amp": "https://www.aliexpress.us/item/x.html?spm=a2&amp;b=3&amp;c=4",
  "id-plain": "https://www.amazon.com/dp/B01MG49ZQ5",
  "id-frag": "https://sevensisterspdx.com/#bowl",
};

function buildPage(cardIds, withDataBlock) {
  const cards = cardIds
    .map(
      (id) => `<article class="card"><div class="card-body">
        <h3 class="card-title"><a href="${RAW[id]}">Title</a></h3>
        <p class="card-store"><a href="/">store</a></p>
      </div></article>`,
    )
    .join("");
  const block = withDataBlock
    ? `<script id="wishlist-data" type="application/json">${JSON.stringify(
        ITEMS.map((i) => ({ id: i.id, url: i.url })),
      )}</script>`
    : "";
  return `<!DOCTYPE html><html><head><title>wishlist</title></head><body>
    <div id="wishlist-app"><div class="cards">${cards}</div></div>
    ${block}
  </body></html>`;
}

/**
 * Boots the shim in jsdom with a scripted backend.
 *
 * responder(url, method) returns {status, body}. Returning a 401 for /api/me is
 * how the dead-token case is exercised.
 */
async function boot({ cardIds, withDataBlock = true, claims = [], responder }) {
  const dom = new JSDOM(buildPage(cardIds, withDataBlock), {
    runScripts: "outside-only",
    pretendToBeVisual: true,
    url: PAGE_URL,
  });

  const requests = [];
  const backend = responder || (() => ({ status: 200, body: {} }));

  dom.window.localStorage.setItem(TOKEN_KEY, "test-token");

  const sandbox = dom.getInternalVMContext();
  sandbox.fetch = (url, init) => {
    const u = String(url);
    const method = (init && init.method) || "GET";
    requests.push({ url: u, method, body: (init && init.body) || "" });
    const r = backend(u, method, requests.length);
    return Promise.resolve({
      status: r.status,
      ok: r.status >= 200 && r.status < 300,
      json: () => Promise.resolve(r.body || {}),
    });
  };

  vm.runInContext(SHIM, sandbox);
  await new Promise((r) => setTimeout(r, 650));
  return { dom, requests };
}

function queriedIds(requests) {
  const out = [];
  for (const r of requests) {
    if (r.url.indexOf("/records/query") >= 0) {
      try {
        out.push(...JSON.parse(r.body).item_ids);
      } catch (e) {
        /* ignore a malformed body; the assertion will fail on the empty list */
      }
    }
  }
  return [...new Set(out)];
}

const results = [];
function record(name, ok, detail) {
  results.push({ name, ok });
  console.log(`${ok ? "PASS" : "FAIL"}  ${name}`);
  if (!ok && detail) console.log("        " + detail);
}

const okMe = { status: 200, body: { namespace: "wishlist", can_read: true } };
const emptyRead = { status: 200, body: { items: [] } };

(async () => {
  // 1. Escaped ampersands must resolve. This is the case that hid a live bug.
  {
    const { dom, requests } = await boot({
      cardIds: ["id-amp"],
      responder: (u) => (u.endsWith("/api/me") ? okMe : emptyRead),
    });
    const ids = queriedIds(requests);
    const controls = dom.window.document.querySelectorAll(".os-claim").length;
    record(
      "escaped ampersands resolve to a control",
      ids.length === 1 && ids[0] === "id-amp" && controls === 1,
      `queried=[${ids}] controls=${controls}`,
    );
  }

  // 2. All three URL shapes on one page.
  {
    const { dom, requests } = await boot({
      cardIds: ["id-amp", "id-plain", "id-frag"],
      responder: (u) => (u.endsWith("/api/me") ? okMe : emptyRead),
    });
    const ids = queriedIds(requests);
    const controls = dom.window.document.querySelectorAll(".os-claim").length;
    const want = ["id-amp", "id-plain", "id-frag"];
    record(
      "three URL shapes on one page",
      want.every((w) => ids.includes(w)) && ids.length === 3 && controls === 3,
      `queried=[${ids}] controls=${controls}`,
    );
  }

  // 3. Duplicate rows: one query, but every row gets a control.
  {
    const { dom, requests } = await boot({
      cardIds: ["id-plain", "id-plain"],
      responder: (u) => (u.endsWith("/api/me") ? okMe : emptyRead),
    });
    const ids = queriedIds(requests);
    const controls = dom.window.document.querySelectorAll(".os-claim").length;
    record(
      "duplicate rows: one query, two controls",
      ids.length === 1 && controls === 2,
      `ids=[${ids}] controls=${controls}`,
    );
  }

  // 4. No data block: nothing to resolve, nothing rendered, no crash.
  {
    const { dom, requests } = await boot({
      cardIds: ["id-plain"],
      withDataBlock: false,
      responder: (u) => (u.endsWith("/api/me") ? okMe : emptyRead),
    });
    record(
      "no #wishlist-data => no controls, no crash",
      queriedIds(requests).length === 0 && dom.window.document.querySelectorAll(".os-claim").length === 0,
      "",
    );
  }

  // 5. Button labels for each claim state.
  for (const [state, claims, wantLabel, wantDisabled] of [
    ["unclaimed", [], "Claim this", false],
    ["claimed by someone", [{ item_id: "id-plain", value: {}, mine: false, updated_at: "x" }], "Claimed", true],
    ["claimed by me", [{ item_id: "id-plain", value: {}, mine: true, updated_at: "x" }], "Yours \u00b7 release", false],
  ]) {
    const { dom } = await boot({
      cardIds: ["id-plain"],
      responder: (u) => (u.endsWith("/api/me") ? okMe : { status: 200, body: { items: claims } }),
    });
    const btn = dom.window.document.querySelector(".os-claim .os-btn");
    const label = btn ? btn.textContent.trim() : "(none)";
    record(`label for ${state}`, label === wantLabel && btn.disabled === wantDisabled, `got ${JSON.stringify(label)} disabled=${btn && btn.disabled}`);
  }

  // 6. Clicking claim issues exactly one PUT against the right item.
  {
    const { dom, requests } = await boot({
      cardIds: ["id-plain"],
      responder: (u, m) => (u.endsWith("/api/me") ? okMe : u.indexOf("/records/query") >= 0 ? emptyRead : { status: 200, body: {} }),
    });
    const btn = dom.window.document.querySelector(".os-claim .os-btn");
    btn.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true }));
    await new Promise((r) => setTimeout(r, 350));

    const writes = requests.filter((r) => r.method !== "GET" && r.url.indexOf("/records/query") < 0);
    record(
      "clicking claim issues one PUT",
      writes.length === 1 && writes[0].method === "PUT" && writes[0].url.indexOf("id-plain") >= 0,
      JSON.stringify(writes.map((w) => w.method + " " + w.url)),
    );
  }

  // 7. A 409 must re-read and show the item as claimed, not as done by us.
  {
    let reads = 0;
    const { dom } = await boot({
      cardIds: ["id-plain"],
      responder: (u) => {
        if (u.endsWith("/api/me")) return okMe;
        if (u.indexOf("/records/query") >= 0) {
          reads++;
          return {
            status: 200,
            body: { items: reads === 1 ? [] : [{ item_id: "id-plain", value: {}, mine: false, updated_at: "x" }] },
          };
        }
        return { status: 409, body: { error: "already_claimed" } };
      },
    });
    const btn = dom.window.document.querySelector(".os-claim .os-btn");
    btn.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true }));
    await new Promise((r) => setTimeout(r, 700));
    const label = dom.window.document.querySelector(".os-claim .os-btn").textContent.trim();
    record("409 then re-read flips the row to Claimed", label === "Claimed", `got ${JSON.stringify(label)}`);
  }

  // 8. A blind viewer renders nothing at all.
  {
    const { dom, requests } = await boot({
      cardIds: ["id-plain"],
      responder: (u) =>
        u.endsWith("/api/me") ? { status: 200, body: { namespace: "wishlist", can_read: false } } : emptyRead,
    });
    const controls = dom.window.document.querySelectorAll(".os-claim").length;
    const queries = requests.filter((r) => r.url.indexOf("/records/query") >= 0).length;
    record("blind viewer: no controls, no query", controls === 0 && queries === 0, `controls=${controls} queries=${queries}`);
  }

  // 9. The most important invariant: no token means no request at all.
  {
    const dom = new JSDOM(buildPage(["id-plain"], true), {
      runScripts: "outside-only",
      pretendToBeVisual: true,
      url: PAGE_URL,
    });
    const requests = [];
    const sandbox = dom.getInternalVMContext();
    sandbox.fetch = (u) => {
      requests.push(String(u));
      return Promise.resolve({ status: 200, ok: true, json: () => Promise.resolve({}) });
    };
    vm.runInContext(SHIM, sandbox);
    await new Promise((r) => setTimeout(r, 400));
    record("no token => zero requests", requests.length === 0, `requests=${JSON.stringify(requests)}`);
  }

  // --- re-render ------------------------------------------------------------
  // The explorer replaces #wishlist-app's children on every filter, sort, and page
  // change. One-shot decoration is therefore wiped, and the whole MutationObserver
  // apparatus exists for this. It is the one behaviour a static-page test cannot
  // reach.
  {
    const dom = new JSDOM(buildPage([], true), {
      runScripts: "outside-only",
      pretendToBeVisual: true,
      url: PAGE_URL,
    });
    const doc = dom.window.document;
    let queries = 0;

    const sandbox = dom.getInternalVMContext();
    sandbox.fetch = (u) => {
      const s = String(u);
      if (s.endsWith("/api/me")) {
        return Promise.resolve({ status: 200, ok: true, json: () => Promise.resolve({ namespace: "wishlist", can_read: true }) });
      }
      if (s.indexOf("/records/query") >= 0) {
        queries++;
        return Promise.resolve({ status: 200, ok: true, json: () => Promise.resolve({ items: [] }) });
      }
      return Promise.resolve({ status: 200, ok: true, json: () => Promise.resolve({}) });
    };
    dom.window.localStorage.setItem(TOKEN_KEY, "test-token");
    vm.runInContext(SHIM, sandbox);

    const container = doc.getElementById("wishlist-app").firstElementChild;
    const renderRow = (item) => {
      const art = doc.createElement("article");
      art.className = "card";
      art.innerHTML = `<div class="card-body"><h3 class="card-title"><a href="${RAW[item]}">t</a></h3></div>`;
      return art;
    };

    // Render 1: a single card.
    container.appendChild(renderRow("id-plain"));
    await new Promise((r) => setTimeout(r, 700));
    record("re-render: first render decorates", doc.querySelectorAll(".os-claim").length === 1, "");

    // Render 2: full replacement with two cards, as a page change does.
    container.innerHTML = "";
    container.appendChild(renderRow("id-plain"));
    container.appendChild(renderRow("id-frag"));
    await new Promise((r) => setTimeout(r, 700));
    record("re-render: replacement re-decorates all rows", doc.querySelectorAll(".os-claim").length === 2, "");

    // Render 3: a filter narrowing to one different card.
    container.innerHTML = "";
    container.appendChild(renderRow("id-frag"));
    await new Promise((r) => setTimeout(r, 700));
    record("re-render: filter swap re-decorates", doc.querySelectorAll(".os-claim").length === 1, "");

    // The claim cache means repeated renders of the same items do not re-query
    // forever. Three renders of overlapping sets should stay in single digits.
    record("re-render: query count stays bounded by the cache", queries <= 6, `queries=${queries}`);

    // Repeated passes over an unchanged row must not stack duplicate controls.
    for (let i = 0; i < 5; i++) {
      container.appendChild(doc.createElement("span"));
      await new Promise((r) => setTimeout(r, 180));
    }
    record(
      "re-render: no duplicate controls after churn",
      doc.querySelectorAll(".os-claim").length === 1,
      `controls=${doc.querySelectorAll(".os-claim").length}`,
    );
  }

  const failed = results.filter((r) => !r.ok).length;
  console.log("---");
  console.log(failed === 0 ? `ALL PASS (${results.length})` : `${failed} of ${results.length} FAILED`);
  console.log(`origin checked: ${ORIGIN} (default)`);
  process.exit(failed ? 1 : 0);
})();
