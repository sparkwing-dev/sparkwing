import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { afterEach, before, beforeEach, describe, it } from "node:test";

type SignInsLib = typeof import("./signIns");
let lib!: SignInsLib;

type Runtime = {
  window?: { __SPARKWING_REQUIRE_LOGIN__?: string };
  document?: { cookie: string };
  fetch: typeof fetch;
};
const runtime = globalThis as unknown as Runtime;

before(async () => {
  runtime.window = {};
  try {
    lib = await import("./signIns");
  } finally {
    delete runtime.window;
  }
});

type Call = { url: string; method: string; headers: Headers };
let calls: Call[] = [];
let respond: (call: Call) => Response;
const realFetch = runtime.fetch;

beforeEach(() => {
  calls = [];
  respond = () => new Response(null, { status: 204 });
  runtime.window = { __SPARKWING_REQUIRE_LOGIN__: "true" };
  runtime.document = { cookie: "__Host-sw_csrf=session-csrf" };
  runtime.fetch = async (input, init) => {
    const call = {
      url: String(input),
      method: init?.method ?? "GET",
      headers: new Headers(init?.headers),
    };
    calls.push(call);
    return respond(call);
  };
});

afterEach(() => {
  delete runtime.window;
  delete runtime.document;
  runtime.fetch = realFetch;
});

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("linkNotice", () => {
  it("says nothing without a result", () => {
    assert.equal(lib.linkNotice(""), null);
    assert.equal(lib.linkNotice("?other=1"), null);
  });

  it("confirms a link by the provider's name", () => {
    assert.deepEqual(lib.linkNotice("?linked=github"), {
      tone: "success",
      message: "GitHub is now a way to sign in to this account.",
    });
  });

  it("never confirms an unknown provider", () => {
    assert.equal(lib.linkNotice("?linked=%3Cb%3Eevil%3C%2Fb%3E"), null);
    assert.equal(lib.linkNotice("?linked=constructor"), null);
  });

  it("says what a refused link means and what to do", () => {
    assert.deepEqual(lib.linkNotice("?refused=identity_linked_elsewhere"), {
      tone: "error",
      message:
        "That sign-in belongs to another Sparkwing account, and accounts cannot be combined. Link a different sign-in.",
    });
  });

  it("words an unknown refusal as a plain failure, never as the URL's text", () => {
    assert.deepEqual(lib.linkNotice("?refused=%3Cb%3Eevil%3C%2Fb%3E"), {
      tone: "error",
      message: lib.linkRefusalText.failed,
    });
    assert.deepEqual(lib.linkNotice("?refused=constructor"), {
      tone: "error",
      message: lib.linkRefusalText.failed,
    });
  });

  it("has a sentence for every reason the controller sends", () => {
    const reasons = (
      JSON.parse(
        readFileSync(join(__dirname, "testdata", "refusal-reasons.json"), "utf8"),
      ) as { flow: string[] }
    ).flow;
    assert.ok(reasons.length > 0);
    assert.deepEqual(Object.keys(lib.linkRefusalText).sort(), [...reasons].sort());
  });
});

describe("signInRows", () => {
  it("lists every offered provider and keeps a linked one no longer offered", () => {
    const rows = lib.signInRows({
      providers: ["google", "github"],
      identities: [
        { provider: "github", email: "octo@example.com", created_at: 1 },
        { provider: "gitlab", email: "", created_at: 2 },
      ],
    });
    assert.deepEqual(
      rows.map((r) => [r.provider, r.linked?.email ?? null]),
      [
        ["google", null],
        ["github", "octo@example.com"],
        ["gitlab", ""],
      ],
    );
  });
});

describe("unlinkSignIn", () => {
  it("sends a DELETE with the CSRF header", async () => {
    assert.deepEqual(await lib.unlinkSignIn("github"), { kind: "unlinked" });
    assert.equal(calls.length, 1);
    assert.equal(calls[0].method, "DELETE");
    assert.equal(calls[0].url, "/api/v1/me/identities/github");
    assert.equal(calls[0].headers.get("X-CSRF-Token"), "session-csrf");
  });

  it("reports the last method and a stale sign-in as answers", async () => {
    respond = () =>
      json(409, { error: { code: "conflict", message: "only one", details: { reason: "last_sign_in_method" } } });
    assert.deepEqual(await lib.unlinkSignIn("google"), { kind: "last" });
    respond = () =>
      json(403, { error: { code: "forbidden", message: "old", details: { reason: "reauth_required" } } });
    assert.deepEqual(await lib.unlinkSignIn("google"), { kind: "reauth" });
  });

  it("throws any other failure", async () => {
    respond = () => json(500, { error: "internal server error" });
    await assert.rejects(lib.unlinkSignIn("google"), /could not complete this request/);
  });

  it("keeps the controller's message on a server failure, beside the support contact", async () => {
    respond = () => json(503, { error: { code: "unavailable", message: "secret encryption is unavailable" } });
    await assert.rejects(
      lib.unlinkSignIn("google"),
      /^Error: Unlink Google: secret encryption is unavailable\. Sparkwing could not complete this request.*contact/,
    );
  });
});
