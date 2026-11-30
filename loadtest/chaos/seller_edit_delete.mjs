// Seller edits and deletes their own items (optional feature, not one of the
// report's TC-01..TC-16). Rules under test:
//   - PUT /api/items/{id}: only the seller, only while the item is upcoming,
//     and the new start_time must still be in the future
//   - DELETE /api/items/{id}: only the seller, only before the auction ends
//     and only if nobody has bid on it; a deleted live item stops accepting bids
//   - photos dropped by an edit or a delete are removed from the image store
//   - both actions land in audit_log
//
// Usage: node chaos/seller_edit_delete.mjs              (docker compose)
//        TARGET=k8s node chaos/seller_edit_delete.mjs   (Kubernetes, k8s/)
// Env:   BASE_URL (default http://localhost:8080)
import { register, createLiveItem, waitFor, sleep, Viewer, check, allPassed, cleanup, psql, bidAndWait } from "./lib.mjs";

const BASE = process.env.BASE_URL || "http://localhost:8080";

// a 1x1 PNG, uploaded like the browser does
const PNG = Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==", "base64");

async function call(method, p, body, token) {
  const res = await fetch(`${BASE}/api${p}`, {
    method,
    headers: { "Content-Type": "application/json", ...(token ? { Authorization: `Bearer ${token}` } : {}) },
    body: body ? JSON.stringify(body) : undefined,
  });
  const text = await res.text();
  return { status: res.status, data: text ? JSON.parse(text) : null };
}
async function upload(token) {
  const form = new FormData();
  form.append("file", new Blob([PNG], { type: "image/png" }), "p.png");
  const res = await fetch(`${BASE}/api/uploads/images`, { method: "POST", headers: { Authorization: `Bearer ${token}` }, body: form });
  if (!res.ok) throw new Error(`upload -> ${res.status} ${await res.text()}`);
  return (await res.json()).url;
}
const imageStatus = async (url) => (await fetch(`${BASE}${url}`)).status;
const minutesFromNow = (m) => new Date(Date.now() + m * 60000).toISOString();
const itemBody = (title, images, over = {}) => ({
  title, description: "seller edit/delete test", image_urls: images, starting_price: 100, bid_increment: 10,
  start_time: minutesFromNow(10), end_time: minutesFromNow(30), ...over,
});

const conns = [];
const itemIds = [];
let userIds = [];
try {
  console.log("==> Creating throwaway users");
  const seller = await register(BASE, "sed-seller", "Sed Seller");
  const other = await register(BASE, "sed-other", "Sed Other");
  const bidder = await register(BASE, "sed-bidder", "Sed Bidder");
  userIds = [seller.id, other.id, bidder.id];

  console.log("==> Editing an upcoming item");
  const [imgA, imgB, imgC] = [await upload(seller.token), await upload(seller.token), await upload(seller.token)];
  const created = await call("POST", "/items", itemBody("SED Upcoming Item", [imgA, imgB]), seller.token);
  const up = created.data;
  itemIds.push(up.id);
  check(created.status === 201 && up.status === "upcoming", `created an upcoming item (${created.status}, ${up.status})`);

  const byOther = await call("PUT", `/items/${up.id}`, itemBody("hijacked", []), other.token);
  check(byOther.status === 403, `another user can't edit it (${byOther.status})`);

  const pastStart = await call("PUT", `/items/${up.id}`, itemBody("SED starts now", [imgA], { start_time: new Date(Date.now() - 1000).toISOString() }), seller.token);
  check(pastStart.status === 400, `an edit that would start it right away is refused (${pastStart.status})`);

  const newStart = minutesFromNow(15);
  const edit = await call("PUT", `/items/${up.id}`, itemBody("SED Edited Title", [imgB, imgC], { starting_price: 250, bid_increment: 25, start_time: newStart }), seller.token);
  const got = (await call("GET", `/items/${up.id}`)).data;
  check(edit.status === 200 && got.title === "SED Edited Title" && got.starting_price === 250 && got.bid_increment === 25
    && new Date(got.start_time).getTime() === new Date(newStart).getTime() && got.image_urls.join() === [imgB, imgC].join(),
  `the seller's edit is saved (${edit.status}: "${got.title}", ${got.starting_price}/${got.bid_increment}, ${got.image_urls.length} photos)`);
  check(got.status === "upcoming", `it is still upcoming (${got.status})`);

  let removedA;
  await waitFor(async () => (removedA = await imageStatus(imgA)) !== 200, 5000, "photo A removed").catch(() => {});
  check(removedA !== 200 && (await imageStatus(imgB)) === 200, `the photo dropped by the edit is gone from the store (${removedA}), the kept one isn't`);

  console.log("==> Editing and deleting a live item");
  const live = await createLiveItem(BASE, seller.token, "SED Live Item Without Bids");
  itemIds.push(live.id);
  const liveEdit = await call("PUT", `/items/${live.id}`, itemBody("too late", [], { start_time: minutesFromNow(5) }), seller.token);
  check(liveEdit.status === 409, `a live item can't be edited (${liveEdit.status})`);

  const withBid = await createLiveItem(BASE, seller.token, "SED Live Item With A Bid");
  itemIds.push(withBid.id);
  const onLive = new Viewer("live", BASE, live.id, { token: bidder.token });
  const onBid = new Viewer("withBid", BASE, withBid.id, { token: bidder.token });
  conns.push(onLive, onBid);
  await Promise.all(conns.map((v) => v.open()));
  await waitFor(() => conns.every((v) => v.got("sync")), 5000, "sync");

  const accepted = await bidAndWait(onBid, 100);
  check(accepted.outcome === "accepted", `a bid on the second live item was accepted (${accepted.outcome})`);
  // straight after the bid: it is in Redis, maybe not in Postgres yet
  const delBid = await call("DELETE", `/items/${withBid.id}`, null, seller.token);
  check(delBid.status === 409 && (await call("GET", `/items/${withBid.id}`)).status === 200,
    `an item that has a bid can't be deleted and is still there (${delBid.status})`);

  const delOther = await call("DELETE", `/items/${live.id}`, null, other.token);
  check(delOther.status === 403, `another user can't delete an item (${delOther.status})`);
  const delLive = await call("DELETE", `/items/${live.id}`, null, seller.token);
  check(delLive.status === 204 && (await call("GET", `/items/${live.id}`)).status === 404,
    `the seller deleted the live item that had no bids (${delLive.status}, then GET -> 404)`);
  await sleep(300);
  const late = await bidAndWait(onLive, 100);
  check(late.outcome === "rejected" && late.reason === "auction_not_live",
    `a bid on the deleted item is refused (${late.outcome}${late.reason ? `: ${late.reason}` : ""})`);

  console.log("==> Deleting the upcoming item");
  const delUp = await call("DELETE", `/items/${up.id}`, null, seller.token);
  check(delUp.status === 204 && (await call("GET", `/items/${up.id}`)).status === 404, `the seller deleted the upcoming item (${delUp.status})`);
  let removedB, removedC;
  await waitFor(async () => (removedB = await imageStatus(imgB)) !== 200 && (removedC = await imageStatus(imgC)) !== 200, 5000, "photos removed").catch(() => {});
  check(removedB !== 200 && removedC !== 200, `its photos are gone from the store (${removedB}, ${removedC})`);

  console.log("==> Deleting an ended item that nobody bid on");
  const short = await createLiveItem(BASE, seller.token, "SED Ended Item", { minutes: 0.05 });
  itemIds.push(short.id);
  let endedStatus;
  await waitFor(async () => (endedStatus = (await call("GET", `/items/${short.id}`)).data.status) === "ended", 20000, "item to end").catch(() => {});
  const delEnded = await call("DELETE", `/items/${short.id}`, null, seller.token);
  check(endedStatus === "ended" && delEnded.status === 409 && (await call("GET", `/items/${short.id}`)).status === 200,
    `an ended item can't be deleted even without bids (${endedStatus}, ${delEnded.status})`);

  const mine = (await call("GET", "/items/mine", null, seller.token)).data.map((i) => i.id);
  check(!mine.includes(up.id) && !mine.includes(live.id) && mine.includes(withBid.id) && mine.includes(short.id), `"my items" lists only the items that weren't deleted (${mine.length})`);

  await sleep(500); // audit_log inserts are fire-and-forget
  const audit = psql(`SELECT string_agg(action, ',' ORDER BY action) FROM audit_log WHERE user_id='${seller.id}' AND action IN ('item.update','item.delete')`);
  check(audit === "item.delete,item.delete,item.update", `audit_log has the edit and both deletes (${audit})`);
} catch (e) {
  check(false, `test aborted: ${e.message}`);
} finally {
  conns.forEach((v) => v.close());
  console.log("==> Cleaning up test data");
  await sleep(1500);
  for (const id of itemIds) await cleanup({ itemId: id, expectedBids: id === itemIds[2] ? 1 : 0 }).catch((e) => console.log(`    cleanup failed: ${e.message}`));
  await cleanup({ userIds }).catch((e) => console.log(`    cleanup failed: ${e.message}`));
}

console.log(allPassed() ? "PASS: sellers can edit upcoming items and delete items nobody has bid on" : "FAIL: seller edit/delete");
process.exit(allPassed() ? 0 : 1);
