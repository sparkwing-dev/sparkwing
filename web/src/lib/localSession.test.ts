import assert from "node:assert/strict";
import { afterEach, describe, it } from "node:test";

import { cancelRun } from "./api";
import {
  codeFromFragment,
  ensureLocalSignIn,
  localSession,
  localSignedIn,
  localSignInFailure,
  logOutLocal,
} from "./localSession";

type FakeWindow = {
  __SPARKWING_REQUIRE_LOGIN__?: string;
  localStorage: Storage;
  location: { hash: string; pathname: string; search: string };
  history: { replaceState: (data: unknown, unused: string, url?: string) => void };
};

function memoryStorage(): Storage {
  const items = new Map<string, string>();
  return {
    get length() {
      return items.size;
    },
    clear: () => items.clear(),
    getItem: (key) => items.get(key) ?? null,
    key: (index) => [...items.keys()][index] ?? null,
    removeItem: (key) => void items.delete(key),
    setItem: (key, value) => void items.set(key, value),
  };
}

const runtime = globalThis as unknown as { window?: FakeWindow; fetch: typeof fetch };
const previousFetch = runtime.fetch;

function page(hash: string, mode = "false"): { w: FakeWindow; replaced: string[] } {
  const replaced: string[] = [];
  const w: FakeWindow = {
    __SPARKWING_REQUIRE_LOGIN__: mode,
    localStorage: memoryStorage(),
    location: { hash, pathname: "/runs", search: "?x=1" },
    history: {
      replaceState: (_data, _unused, url) => {
        replaced.push(url ?? "");
        w.location.hash = "";
      },
    },
  };
  runtime.window = w;
  return { w, replaced };
}

afterEach(() => {
  delete runtime.window;
  runtime.fetch = previousFetch;
});

describe("codeFromFragment", () => {
  it("reads the sign-in code from the fragment only", () => {
    assert.equal(codeFromFragment("#code=abc%2Fdef"), "abc/def");
    assert.equal(codeFromFragment("#x=1&code=zz"), "zz");
    assert.equal(codeFromFragment(""), null);
    assert.equal(codeFromFragment("#codex=1"), null);
  });
});

describe("local sign-in", () => {
  it("drops the code from history, exchanges it and sends the token as a bearer", async () => {
    const { w, replaced } = page("#code=one-time");
    const calls: { url: string; body?: string; auth: string | null; cookie: string | null }[] = [];
    runtime.fetch = async (input, init) => {
      const headers = new Headers(init?.headers);
      calls.push({ url: String(input), body: init?.body as string | undefined, auth: headers.get("Authorization"), cookie: headers.get("Cookie") });
      if (String(input) === "/login") {
        assert.deepEqual(replaced, ["/runs?x=1"], "the code left history before the exchange");
        return Response.json({ token: "session-one" });
      }
      return new Response(null, { status: 204 });
    };
    await cancelRun("run-one");
    assert.equal(w.location.hash, "");
    assert.equal(calls[0].url, "/login");
    assert.equal(calls[0].body, JSON.stringify({ code: "one-time" }));
    assert.equal(w.localStorage.getItem("sparkwing.localSession"), "session-one");
    assert.equal(calls[1].auth, "Bearer session-one");
    assert.equal(calls[1].cookie, null);
    assert.equal(localSignedIn(), true);
  });

  it("keeps no token and says why when the exchange is refused", async () => {
    const { w } = page("#code=spent");
    runtime.fetch = async () =>
      Response.json({ error: { code: "unauthenticated", message: "this sign-in link is invalid, expired or already used" } }, { status: 401 });
    await (ensureLocalSignIn() ?? Promise.resolve());
    assert.equal(w.localStorage.getItem("sparkwing.localSession"), null);
    assert.equal(localSession(), null);
    assert.equal(localSignInFailure(), "this sign-in link is invalid, expired or already used");
    page("#code=unanswered");
    runtime.fetch = async () => {
      throw new TypeError("network down");
    };
    await (ensureLocalSignIn() ?? Promise.resolve());
    assert.equal(localSignInFailure(), "the controller did not answer");
  });

  it("clears a damaged link once and still sends the request", async () => {
    const { w, replaced } = page("#code=%E0");
    const urls: string[] = [];
    runtime.fetch = async (input) => {
      urls.push(String(input));
      return new Response(null, { status: 204 });
    };
    await cancelRun("run-one");
    await cancelRun("run-two");
    assert.deepEqual(replaced, ["/runs?x=1"]);
    assert.equal(w.location.hash, "");
    assert.deepEqual(urls, ["/api/v1/runs/run-one/cancel", "/api/v1/runs/run-two/cancel"]);
    assert.equal(localSignInFailure(), "the sign-in link is damaged");
  });

  it("says when the controller's answer could not be read", async () => {
    page("#code=garbled");
    runtime.fetch = async () => new Response("<html>proxy</html>", { status: 200 });
    await (ensureLocalSignIn() ?? Promise.resolve());
    assert.equal(localSignInFailure(), "the controller's answer could not be read");
  });

  it("says when the browser refuses to store the session", async () => {
    const { w } = page("#code=blocked");
    w.localStorage.setItem = () => {
      throw new DOMException("blocked", "SecurityError");
    };
    runtime.fetch = async () => Response.json({ token: "session-new" });
    await (ensureLocalSignIn() ?? Promise.resolve());
    assert.equal(localSignInFailure(), "this browser blocks storage for this page. Allow this page to store data");
    assert.equal(localSession(), null);
  });

  it("revokes the session a new sign-in replaces", async () => {
    const { w } = page("#code=fresh");
    w.localStorage.setItem("sparkwing.localSession", "session-old");
    const calls: { url: string; auth: string | null }[] = [];
    runtime.fetch = async (input, init) => {
      calls.push({ url: String(input), auth: new Headers(init?.headers).get("Authorization") });
      return String(input) === "/login" ? Response.json({ token: "session-new" }) : new Response(null, { status: 503 });
    };
    await (ensureLocalSignIn() ?? Promise.resolve());
    assert.deepEqual(calls, [
      { url: "/login", auth: null },
      { url: "/logout", auth: "Bearer session-old" },
    ]);
    assert.equal(w.localStorage.getItem("sparkwing.localSession"), "session-new");
    assert.equal(localSignInFailure(), null);
  });

  it("allows authenticated requests while replacement logout is hung", async () => {
    const { w } = page("#code=fresh");
    w.localStorage.setItem("sparkwing.localSession", "old");
    runtime.fetch = async (input, init) => {
      if (String(input) === "/login") {
        assert.ok(init?.signal);
        return Response.json({ token: "new" });
      }
      if (String(input) === "/logout") {
        assert.ok(init?.signal);
        return new Promise<Response>(() => {});
      }
      assert.equal(new Headers(init?.headers).get("Authorization"), "Bearer new");
      return new Response(null, { status: 204 });
    };
    await cancelRun("run-one");
    assert.equal(localSession(), "new");
  });

  it("ignores a fragment outside the local dashboard", async () => {
    const { replaced } = page("#code=planted", "true");
    let calls = 0;
    runtime.fetch = async () => {
      calls++;
      return new Response(null, { status: 204 });
    };
    await (ensureLocalSignIn() ?? Promise.resolve());
    assert.equal(calls, 0);
    assert.deepEqual(replaced, []);
    assert.equal(localSession(), null);
  });

  it("forgets the token only after the controller revokes it", async () => {
    const { w } = page("");
    w.localStorage.setItem("sparkwing.localSession", "session-two");
    const calls: { url: string; method?: string; auth: string | null }[] = [];
    runtime.fetch = async (input, init) => {
      calls.push({ url: String(input), method: init?.method, auth: new Headers(init?.headers).get("Authorization") });
      return new Response(null, { status: 503 });
    };
    await assert.rejects(logOutLocal(), /still active/);
    assert.equal(w.localStorage.getItem("sparkwing.localSession"), "session-two");
    runtime.fetch = async () => new Response(null, { status: 204 });
    await logOutLocal();
    assert.deepEqual(calls, [{ url: "/logout", method: "POST", auth: "Bearer session-two" }]);
    assert.equal(localSession(), null);
  });
});
