// The ADB setup sequence against a fake tablet. Run: node --test test/web/*.test.mjs
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { test } from "node:test";
import { PACKAGE, quote, setup, SetupError, stayUnfrozen } from "../../internal/web/static/pair-usb-setup.js";

const APK = "/data/local/tmp/floox-companion.apk";

// A tablet whose launcher freezes the app `freezeAfter` ms after the install.
class Tablet {
  constructor({ freezeAfter = Infinity, enableWorks = true, storage = true, replies = {} } = {}) {
    Object.assign(this, { freezeAfter, enableWorks, storage, replies });
    this.log = [];
    this.steps = [];
    this.files = new Map();
    this.now = 0;
    this.enabled = true;
  }

  sleep = async (ms) => {
    this.now += ms;
    if (this.now >= this.freezeAfter) {
      this.enabled = false;
      this.freezeAfter = Infinity;
    }
  };

  async push(path, bytes) {
    this.files.set(path, bytes);
  }

  async exec(command) {
    this.log.push(command);
    for (const [prefix, reply] of Object.entries(this.replies)) if (command.startsWith(prefix)) return reply;
    let output = "";
    if (command.startsWith("pm install")) output = this.files.has(APK) ? "Success\n" : "Error: no such file\n";
    if (command.startsWith("rm -f")) this.files.delete(APK);
    if (command.startsWith("appops get")) output = `Uid mode: MANAGE_EXTERNAL_STORAGE: ${this.storage ? "allow" : "default"}\n`;
    if (command.startsWith("pm list packages -d") && !this.enabled) output = `package:${PACKAGE}\n`;
    if (command.startsWith("pm enable") && this.enableWorks) this.enabled = true;
    if (command.startsWith("am start")) output = this.enabled ? "Starting: Intent { }\n" : "Error: Activity class does not exist.\n";
    return { output, exitCode: 0 };
  }

  setup(options = {}) {
    return setup(this, {
      apk: async () => new Uint8Array([1]),
      server: "https://floox.test",
      code: "ABCD2345",
      sleep: this.sleep,
      onStep: (step) => this.steps.push(step),
      ...options,
    });
  }

  ran(prefix) {
    return this.log.some((command) => command.startsWith(prefix));
  }
}

const fails = (step, detail) => (error) => error instanceof SetupError && error.step === step && detail.test(error.message);

test("installs, grants, unfreezes and starts pairing", async () => {
  const tablet = new Tablet({ freezeAfter: 3000 });
  await tablet.setup();
  assert.deepEqual(tablet.steps, ["install", "permissions", "unfreeze", "battery", "pair"]);
  assert.deepEqual(
    tablet.log.filter((command) => !command.startsWith("pm list")),
    [
      `pm install -r ${APK}`,
      `rm -f ${APK}`,
      `appops set --uid ${PACKAGE} MANAGE_EXTERNAL_STORAGE allow`,
      `appops get ${PACKAGE} MANAGE_EXTERNAL_STORAGE`,
      `appops set --uid ${PACKAGE} REQUEST_INSTALL_PACKAGES allow`,
      `pm enable ${PACKAGE}`,
      `dumpsys deviceidle whitelist +${PACKAGE}`,
      `am start -n ${PACKAGE}/.AdbPair --es server 'https://floox.test' --es code 'ABCD2345'`,
    ],
  );
  assert.equal(tablet.files.size, 0);
});

test("waits for a late freeze before pairing", async () => {
  const tablet = new Tablet({ freezeAfter: 15000 });
  await tablet.setup();
  assert.equal(tablet.now, 15000);
  assert.ok(tablet.ran("am start"));
  assert.ok(tablet.enabled);
});

test("goes on when the launcher never freezes the app", async () => {
  const tablet = new Tablet();
  await tablet.setup();
  assert.equal(tablet.now, 20000);
  assert.ok(!tablet.ran("pm enable"));
  assert.ok(tablet.ran("am start"));
});

test("stops when the app stays frozen, then resumes there", async () => {
  const tablet = new Tablet({ freezeAfter: 500, enableWorks: false });
  await assert.rejects(tablet.setup(), fails("unfreeze", /^/));
  assert.ok(!tablet.ran("am start"));

  // The user takes the app off the launcher's freeze list, then checks again.
  tablet.enabled = true;
  tablet.log = [];
  const before = tablet.now;
  await tablet.setup({ from: "unfreeze", apk: () => assert.fail("downloaded the app again") });
  assert.equal(tablet.now, before);
  assert.ok(!tablet.ran("pm install"));
  assert.ok(tablet.ran("am start"));
});

test("stops when file access is not granted", async () => {
  const tablet = new Tablet({ storage: false });
  await assert.rejects(tablet.setup(), fails("permissions", /MANAGE_EXTERNAL_STORAGE: default/));
  assert.ok(!tablet.ran("am start"));
});

test("keeps a newer app and pairs with it", async () => {
  const output = "Failure [INSTALL_FAILED_VERSION_DOWNGRADE: Downgrade detected]\n";
  const tablet = new Tablet({ replies: { "pm install": { output, exitCode: 1 } } });
  await tablet.setup();
  assert.ok(!tablet.ran("pm uninstall"));
  assert.ok(tablet.ran("am start"));
});

test("uninstalls an app with another signature only when told to", async () => {
  const output = "Failure [INSTALL_FAILED_UPDATE_INCOMPATIBLE: signatures do not match]\n";
  const tablet = new Tablet({ replies: { "pm install": { output, exitCode: 1 } } });
  await assert.rejects(tablet.setup(), fails("signature", /signatures do not match/));
  assert.ok(!tablet.ran("pm uninstall"));

  tablet.replies = {};
  tablet.log = [];
  await tablet.setup({ replace: true });
  assert.deepEqual(tablet.log.slice(0, 2), [`pm uninstall ${PACKAGE}`, `pm install -r ${APK}`]);
  assert.ok(tablet.ran("am start"));
});

test("reports a refused install and removes the file", async () => {
  const output = "Failure [INSTALL_FAILED_INSUFFICIENT_STORAGE]\n";
  const tablet = new Tablet({ replies: { "pm install": { output, exitCode: 1 } } });
  await assert.rejects(tablet.setup(), fails("install", /INSTALL_FAILED_INSUFFICIENT_STORAGE/));
  assert.equal(tablet.files.size, 0);
  assert.ok(!tablet.ran("appops"));
});

test("knows whether the app came off the freeze list", async () => {
  const reply = (output) => ({ exec: async () => ({ output, exitCode: 0 }) });
  assert.equal(await stayUnfrozen(reply("unfrozen\n")), true);
  assert.equal(await stayUnfrozen(reply("java.lang.NoSuchMethodException\nstill listed\n")), false);
  assert.equal(await stayUnfrozen(reply("Error: could not find class\n")), false);
});

test("a failed battery setting does not stop pairing", async () => {
  const tablet = new Tablet({ replies: { dumpsys: { output: "Unknown package", exitCode: 255 } } });
  await tablet.setup();
  assert.ok(tablet.ran("am start"));
});

test("reports a start that am only mentions in its output", async () => {
  const tablet = new Tablet({ replies: { "am start": { output: "Starting: Intent { }\nError type 3\n", exitCode: 0 } } });
  await assert.rejects(tablet.setup(), fails("pair", /Error type 3/));
});

test("a real shell reads quoted arguments back unchanged", () => {
  for (const arg of ["http://floox.test/a b", `https://x/'"$(id)\`id\`;&|\\`, "it's", "''", ""]) {
    assert.equal(execFileSync("sh", ["-c", `printf %s ${quote(arg)}`], { encoding: "utf8" }), arg);
  }
});

test("a server address with spaces and quotes stays one argument", async () => {
  const tablet = new Tablet();
  const server = `https://floox.test/a b'; reboot; "`;
  await tablet.setup({ from: "pair", server });
  const args = execFileSync("sh", ["-c", tablet.log[0].replace("am start", "printf '%s\\n'")], { encoding: "utf8" });
  assert.deepEqual(args.trimEnd().split("\n"), ["-n", `${PACKAGE}/.AdbPair`, "--es", "server", server, "--es", "code", "ABCD2345"]);
});
