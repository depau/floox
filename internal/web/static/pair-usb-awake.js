// stayAwake keeps the screen on while work runs, where the browser can.
export async function stayAwake(work, { wakeLock } = navigator, page = document) {
  const locks = []; // promises: a lock granted after the work ends is released too
  const hold = () => {
    if (page.visibilityState === "visible") locks.push(wakeLock?.request("screen").catch(() => null));
  };
  hold();
  page.addEventListener("visibilitychange", hold); // the browser releases the lock of a hidden page
  try {
    return await work();
  } finally {
    page.removeEventListener("visibilitychange", hold);
    for (const lock of locks) lock?.then((held) => held?.release()).catch(() => {});
  }
}
