// "Pair with a cable": connects to the tablet over WebUSB, sets up Floox Companion with
// pair-usb-setup.js and follows the pairing. ?state=<data-state> only shows that screen.
import { Adb, AdbDaemonTransport, AdbDaemonWebUsbDeviceManager, AdbWebCredentialStore } from "./vendor/webadb.js";
import { stayAwake } from "./pair-usb-awake.js";
import { setup, SetupError, stayUnfrozen, STEPS } from "./pair-usb-setup.js";

const root = document.getElementById("pair-usb");
const usb = AdbDaemonWebUsbDeviceManager.BROWSER;
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

const ALLOW_WAIT = 60_000; // for a tap on the tablet's "Allow USB debugging?" prompt
const SIGN_IN_WAIT = 180_000; // from enrolling to the tablet's first sign-in

// Problem is a failure other than a refused step; kind names a screen or a text below.
class Problem extends Error {
  constructor(kind) {
    super(kind);
    this.kind = kind;
  }
}

const TEXTS = {
  install: ["Could not install Floox Companion.", "If Floox Companion is already on the tablet, uninstall it there, then try again."],
  permissions: ["Could not give Floox Companion file access.", "On the tablet, allow it to access all files, then try again."],
  pair: ["Could not open Floox Companion.", "Unlock the tablet, then try again."],
  download: ["Could not download Floox Companion.", "The Floox server gets it from GitHub. Check the server's internet connection."],
  server: ["Floox did not answer.", "Check your connection. You may have to sign in again."],
  expired: ["The pairing code has expired.", "Try again to get a new one."],
  stalled: ["The tablet has not signed in.", "Floox Companion on the tablet shows what went wrong."],
  unplugged: ["The tablet was disconnected.", "Plug it back in and unlock it, then try again."],
  blocked: ["This browser may not open the tablet.", "On Linux, add a udev rule for Android devices, then plug the tablet back in."],
  unknown: ["Setup stopped.", "Unplug the cable, plug it back in and try again."],
};

let adb = null; // the open connection, null once the tablet is gone
let retry = connect;

function show(state) {
  for (const section of root.querySelectorAll("[data-state]")) section.hidden = section.dataset.state !== state;
  document.getElementById("pair-usb-cancel").hidden = state === "paired";
  scrollTo(0, 0);
  root.querySelector(`[data-state="${state}"] h2`)?.focus();
}

function mark(current) {
  const at = STEPS.indexOf(current);
  for (const row of root.querySelectorAll("[data-step]")) {
    const index = STEPS.indexOf(row.dataset.step); // -1 for the closing "Done"
    row.classList.toggle("done", index >= 0 && index < at);
    if (index === at) row.setAttribute("aria-current", "step");
    else row.removeAttribute("aria-current");
  }
}

function name(tablet) {
  for (const element of root.querySelectorAll("[data-tablet]")) element.textContent = tablet || element.dataset.tablet;
}

function hint(waited) {
  document.getElementById("pair-usb-confirm").hidden = waited < 5_000;
  document.getElementById("pair-usb-late").hidden = waited < 60_000;
}

function fail(step, error) {
  console.error("Pairing over USB failed", step, error);
  let kind = error instanceof SetupError ? error.step : error instanceof Problem ? error.kind : "unknown";
  // A lost connection fails whatever command was running.
  if (step && !adb && kind !== "download" && kind !== "server") kind = "unplugged";
  retry = step && adb ? () => run(step) : connect;
  if (kind === "busy" || kind === "denied") return show(kind);
  if (kind === "unfreeze") return show("frozen");
  if (kind === "signature") {
    retry = () => run("install", true);
    return show("replace");
  }
  const [title, text] = TEXTS[kind];
  document.getElementById("pair-usb-problem").textContent = title;
  document.getElementById("pair-usb-advice").textContent = text;
  const detail = document.getElementById("pair-usb-detail");
  detail.textContent = kind === "unknown" || error instanceof SetupError ? error.message : "";
  detail.hidden = !detail.textContent || kind === "unplugged";
  show("failed");
}

async function connect() {
  show("connect");
  const button = document.getElementById("pair-usb-choose");
  button.disabled = true;
  try {
    const device = await usb.requestDevice();
    if (!device) return; // the browser's list was closed
    adb = await open(device);
  } catch (error) {
    return fail(null, error);
  } finally {
    button.disabled = false;
  }
  const lost = () => (adb = null);
  adb.disconnected.then(lost, lost);
  name(adb.banner.model);
  await run(STEPS[0]);
}

async function open(device) {
  let connection;
  try {
    connection = await device.connect();
  } catch (error) {
    console.error("Could not open the tablet", error);
    throw new Problem({ SecurityError: "blocked", NotFoundError: "unplugged" }[error.name] ?? "busy");
  }
  let timer;
  const refused = new Promise((_, reject) => (timer = setTimeout(reject, ALLOW_WAIT, new Problem("denied"))));
  const gone = new Promise((_, reject) => {
    navigator.usb.addEventListener("disconnect", (event) => event.device === device.raw && reject(new Problem("unplugged")));
  });
  try {
    const transport = AdbDaemonTransport.authenticate({
      serial: device.serial,
      connection,
      credentialStore: new AdbWebCredentialStore("Floox"),
    });
    return new Adb(await Promise.race([transport, refused, gone]));
  } catch (error) {
    device.raw.close().catch(() => {}); // or the next try finds the tablet busy
    throw error instanceof Problem ? error : new Problem("denied");
  } finally {
    clearTimeout(timer);
  }
}

// connected stops waiting for the tablet once the cable is out.
function connected(work) {
  const lost = () => {
    throw new Problem("unplugged");
  };
  return adb ? Promise.race([work(adb), adb.disconnected.then(lost, lost)]) : Promise.reject(new Problem("unplugged"));
}

const tablet = {
  exec: (command) =>
    connected(async (adb) => {
      // An array, because Tango splits a string on its spaces.
      const { stdout, stderr, exitCode } = await adb.subprocess.shellProtocol.spawnWaitText([command]);
      return { output: stdout + stderr, exitCode };
    }),
  push: (path, bytes) =>
    connected(async (adb) => {
      const sync = await adb.sync();
      try {
        await sync.write({ filename: path, file: new Blob([bytes]).stream() });
      } finally {
        await sync.dispose();
      }
    }),
};

async function run(from, replace = false) {
  let step = from;
  const onStep = (name) => mark((step = name));
  hint(0);
  onStep(from);
  show("setup");
  try {
    const pairing = await issue();
    await setup(tablet, { apk, sleep, from, replace, onStep, server: pairing.server, code: pairing.code });
    await finish(await paired(pairing.statusURL));
  } catch (error) {
    fail(step, error);
  }
}

// An expired session redirects to the sign-in page, which "manual" turns into a failure.
async function request(url, options) {
  const response = await fetch(url, { redirect: "manual", ...options }).catch(() => null);
  if (!response?.ok) throw new Problem("server");
  return response;
}

async function issue() {
  const response = await request("/settings/devices/pair", {
    method: "POST",
    headers: { Accept: "application/json" },
    body: new URLSearchParams({ csrf: root.dataset.csrf, code: root.dataset.code }),
  });
  const pairing = await response.json();
  root.dataset.code = pairing.code; // a retry keeps it while it is live
  return pairing;
}

async function apk() {
  const response = await fetch("/companion.apk").catch(() => null);
  if (!response?.ok) throw new Problem("download");
  return response.arrayBuffer().catch(() => {
    throw new Problem("download");
  });
}

// paired waits for the tablet's first sign-in. While the code is unused the app may be asking
// to switch from Onyx: it redeems the code only after that.
async function paired(statusURL) {
  const started = Date.now();
  let enrolled = 0;
  for (let misses = 0; ; await sleep(2000)) {
    let status;
    try {
      status = await (await request(statusURL)).json();
      misses = 0;
    } catch (error) {
      if (++misses > 15) throw error;
      continue;
    }
    if (status.state === "connected") return status.device;
    if (status.state === "expired") throw new Problem("expired");
    if (status.state === "enrolled") {
      enrolled ||= Date.now();
      if (Date.now() - enrolled > SIGN_IN_WAIT) throw new Problem("stalled");
    }
    hint(enrolled ? 0 : Date.now() - started);
  }
}

async function finish(device) {
  document.getElementById("pair-usb-freeze").hidden = await stayUnfrozen(tablet).catch(() => false);
  adb?.close().catch(() => {});
  name(device?.name);
  // The list was rendered before this tablet was paired.
  const page = await request(location.pathname).then((response) => response.text(), () => "");
  const list = new DOMParser().parseFromString(page, "text/html").getElementById("pair-usb-devices");
  if (list) document.getElementById("pair-usb-devices").replaceWith(list);
  show("paired");
}

function preview(state) {
  if (!root.querySelector(`[data-state="${CSS.escape(state)}"]`)) return false;
  mark(state === "frozen" ? "unfreeze" : state === "failed" || state === "replace" ? "install" : "pair");
  name("Note Air 2 Plus");
  hint(5_000);
  show(state);
  return true;
}

root.addEventListener("click", (event) => {
  const action = event.target.closest("[data-action]")?.dataset.action;
  if (action === "continue") show("connect");
  if (action === "choose") stayAwake(connect);
  if (action === "retry") stayAwake(retry);
});

document.getElementById("pair-usb-continue").hidden = false; // of no use without this script
// Between two USB-C devices the tablet may control the connection, which hides it from the browser.
document.getElementById("pair-usb-role").hidden = !/Android/.test(navigator.userAgentData?.platform || navigator.userAgent);
if (!preview(new URLSearchParams(location.search).get("state") ?? "") && !usb) {
  show(isSecureContext ? "unsupported" : "insecure");
}
