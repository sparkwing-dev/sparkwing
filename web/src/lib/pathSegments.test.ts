import assert from "node:assert/strict";
import { afterEach, before, beforeEach, describe, it } from "node:test";

type Call = [name: string, run: (id: string) => Promise<unknown>];
let calls: Call[] = [];

before(async () => {
  const [api, teams, githubApp, gitCredentials, secrets, operator, signIns] = await Promise.all([
    import("./api"),
    import("./teams"),
    import("./githubApp"),
    import("./gitCredentials"),
    import("./secrets"),
    import("./operator"),
    import("./signIns"),
  ]);
  calls = [
    ["read a schedule", api.getCron],
    ["pause a schedule", api.pauseCron],
    ["run a schedule", api.runCronNow],
    ["change a role", (id) => teams.changeMemberRole(id, "owner")],
    ["remove a member", teams.removeMember],
    ["revoke an invitation", teams.revokeInvitation],
    ["accept an invitation", teams.acceptInvitation],
    ["revoke a token", teams.revokeTeamToken],
    ["process a push again", githubApp.processGitHubDeliveryAgain],
    ["confirm a git credential", (id) => gitCredentials.confirmGitCredential(id, "SHA256:x", "")],
    ["delete a git credential", (id) => gitCredentials.deleteGitCredential(id, "")],
    ["delete a secret", (name) => secrets.deleteSecret({ name, repo_key: "", pipeline: "" })],
    ["read a team as operator", (id) => operator.getOperatorTeam(id)],
    ["grant standing", (id) => operator.approveStandingRequest(id, "request", "reason")],
    ["decline standing", (id) => operator.declineStandingRequest(id, "request", "reason")],
    ["unlink a sign-in", signIns.unlinkSignIn],
  ];
});

describe("identifiers in request paths", () => {
  const previousFetch = globalThis.fetch;
  let sent: string[] = [];

  beforeEach(() => {
    sent = [];
    globalThis.fetch = async (input) => {
      sent.push(String(input));
      return Response.json({});
    };
  });
  afterEach(() => {
    globalThis.fetch = previousFetch;
  });

  for (const id of ["", ".", ".."]) {
    it(`never sends a request for ${JSON.stringify(id)}`, async () => {
      for (const [name, run] of calls) {
        await run(id).catch((error: Error) => {
          assert.match(error.message, /invalid path segment/, name);
        });
      }
      assert.deepEqual(sent, []);
    });
  }

  it("escapes every other identifier into one segment", async () => {
    for (const [name, run] of calls) {
      sent = [];
      await run("a/b?c");
      assert.equal(sent.length, 1, name);
      assert.match(sent[0], /\/a%2Fb%3Fc(\/|\?|$)/, name);
    }
  });
});
