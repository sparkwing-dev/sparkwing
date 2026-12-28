import assert from "node:assert/strict";
import { join } from "node:path";
import { before, describe, it } from "node:test";
import { ESLint } from "eslint";

const webRoot = join(__dirname, "..", "..");

describe("the swallowed-read lint rule", () => {
  let eslint!: ESLint;
  before(() => {
    eslint = new ESLint({ cwd: webRoot });
  });

  async function reports(handler: string, file = "src/lib/probe.ts"): Promise<number> {
    const [result] = await eslint.lintText(
      `declare function read(): Promise<unknown>;\ndeclare function note(e: unknown): void;\nexport const answer = () => read()${handler};\n`,
      { filePath: join(webRoot, file) },
    );
    return result.messages.filter((message) => message.ruleId === "no-restricted-syntax").length;
  }

  for (const handler of [
    ".catch(() => null)",
    ".catch(() => undefined)",
    ".catch(() => [])",
    ".catch(() => ({ runs: [] }))",
    '.catch(() => "")',
    ".catch(() => ``)",
    ".catch(() => {})",
    ".catch(() => { return null; })",
    ".catch(function () { return null; })",
    ".catch((e) => ({ state: String(e) }))",
    ".then((v) => v, () => null)",
  ]) {
    it(`refuses ${handler}`, async () => {
      assert.equal(await reports(handler), 1);
    });
  }

  for (const handler of [
    "",
    ".then(() => null)",
    ".then((v) => v, (e) => { throw e; })",
    ".catch((e) => { throw new Error(String(e)); })",
    ".catch((e) => note(e))",
  ]) {
    it(`allows ${handler || "an unhandled read"}`, async () => {
      assert.equal(await reports(handler), 0);
    });
  }

  it("covers the readers, not their tests", async () => {
    assert.equal(await reports(".catch(() => null)", "src/lib/probe.test.ts"), 0);
  });
});
