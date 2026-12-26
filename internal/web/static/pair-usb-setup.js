// The ADB commands that set up Floox Companion on a tablet, without any browser or USB code.
// Tests: node --test test/web/*.test.mjs

export const PACKAGE = "eu.depau.floox.companion";
export const STEPS = ["install", "permissions", "unfreeze", "battery", "pair"];

const APK = "/data/local/tmp/floox-companion.apk";
const POLL = 500;
// The BOOX launcher freezes a new app up to a few seconds after its install.
const FREEZE_WAIT = 20000;

export class SetupError extends Error {
  constructor(step, detail) {
    super(detail);
    this.step = step;
  }
}

// quote makes any string one literal argument of the tablet's shell.
export function quote(arg) {
  return "'" + String(arg).replaceAll("'", "'\\''") + "'";
}

/**
 * Runs the steps in order, starting at `from`. Throws SetupError for a step the tablet refused;
 * its step is "signature" when the app there has another signature, which only `replace` gets past.
 *
 * @param device { exec(command) => {output, exitCode}, push(path, bytes) }
 * @param options.apk      () => bytes of the companion APK, called only by the install step
 * @param options.server   this Floox server's address
 * @param options.code     pairing code
 * @param options.from     step to resume at, the install by default
 * @param options.replace  uninstall the app that is on the tablet first
 * @param options.onStep   called with each step's name as it starts
 * @param options.sleep    (ms) => Promise
 */
export async function setup(device, { apk, server, code, from = "install", replace = false, onStep = () => {}, sleep }) {
  const run = {
    install: () => install(device, apk, replace),
    permissions: async () => {
      await allowFiles(device);
      // For its own updates, each confirmed on the tablet. Without it the app asks for it then.
      await device.exec(`appops set --uid ${PACKAGE} REQUEST_INSTALL_PACKAGES allow`);
    },
    // When resuming here the launcher's freeze has already landed.
    unfreeze: () => unfreeze(device, sleep, from === "unfreeze" ? 0 : FREEZE_WAIT),
    // Pairing works without it.
    battery: () => device.exec(`dumpsys deviceidle whitelist +${PACKAGE}`),
    pair: () => pair(device, server, code),
  };
  for (const step of STEPS.slice(STEPS.indexOf(from))) {
    onStep(step);
    await run[step]();
  }
}

async function install(device, apk, replace) {
  await device.push(APK, await apk());
  let result;
  try {
    if (replace) await device.exec(`pm uninstall ${PACKAGE}`); // a failure shows in the install
    result = await device.exec(`pm install -r ${APK}`);
  } finally {
    await device.exec(`rm -f ${APK}`).catch(() => {});
  }
  if (result.exitCode === 0 && /^Success/m.test(result.output)) return;
  // The tablet has a newer app, which works with older servers too.
  if (/INSTALL_FAILED_VERSION_DOWNGRADE/.test(result.output)) return;
  const conflict = /INSTALL_FAILED_UPDATE_INCOMPATIBLE/.test(result.output);
  throw new SetupError(conflict ? "signature" : "install", result.output.trim());
}

async function allowFiles(device) {
  const set = await device.exec(`appops set --uid ${PACKAGE} MANAGE_EXTERNAL_STORAGE allow`);
  const get = await device.exec(`appops get ${PACKAGE} MANAGE_EXTERNAL_STORAGE`);
  if (!/MANAGE_EXTERNAL_STORAGE: allow/.test(get.output)) {
    throw new SetupError("permissions", (set.output.trim() || get.output.trim()));
  }
}

// frozen: BOOX freezes an app by disabling its package.
async function frozen(device) {
  const { output } = await device.exec(`pm list packages -d ${PACKAGE}`);
  return output.split(/\s+/).includes(`package:${PACKAGE}`);
}

// Waits for the launcher's freeze, so it can't stop the app while it pairs, then undoes it.
async function unfreeze(device, sleep, wait) {
  for (let waited = 0; !(await frozen(device)); waited += POLL) {
    if (waited >= wait) return;
    await sleep(POLL);
  }
  const { output } = await device.exec(`pm enable ${PACKAGE}`);
  if (await frozen(device)) throw new SetupError("unfreeze", output.trim());
}

// Takes the app off BOOX's freeze list for good, by running the app's own FreezeCheck as the
// shell. Called after pairing, when the launcher has long finished listing the new app.
export async function stayUnfrozen(device) {
  const { output } = await device.exec(
    `CLASSPATH=$(pm path ${PACKAGE} | cut -d: -f2) app_process / ${PACKAGE}.FreezeCheck`,
  );
  return /^unfrozen$/m.test(output);
}

async function pair(device, server, code) {
  const { output, exitCode } = await device.exec(
    `am start -n ${PACKAGE}/.AdbPair --es server ${quote(server)} --es code ${quote(code)}`,
  );
  // am reports some failures only in its output.
  if (exitCode !== 0 || /^Error|Exception/m.test(output)) throw new SetupError("pair", output.trim());
}
