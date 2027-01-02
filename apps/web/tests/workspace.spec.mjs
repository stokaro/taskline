import { test as base, expect } from "@playwright/test";
import AccessibilityBuilder from "@axe-core/playwright";
import { spawn, execFileSync } from "node:child_process";
import { createHash, generateKeyPairSync } from "node:crypto";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { createServer } from "node:net";
import { once } from "node:events";

// Chromium fetches a service worker outside the page's TLS context.
// Trust just this test worker's ephemeral SPKI for the loopback server.
const keys = generateKeyPairSync("ec", {namedCurve:"prime256v1"});
const spki = keys.publicKey.export({format:"der",type:"spki"});
const pin = createHash("sha256").update(spki).digest("base64");

const server = resolve("dist/taskline-server");
const native = resolve("dist/taskline");
const test = base.extend({
  host: async ({page}, use) => {
    const dir = mkdtempSync("/tmp/taskline-web-");
    const options = ["-data", dir];
    const command = name => execFileSync(server, [name,...options], {encoding:"utf8"}).trim();
    const owner = command("init");
    const reader = command("reader");
    const key = join(dir,"key.pem");
    const cert = join(dir,"cert.pem");
    writeFileSync(key,keys.privateKey.export({type:"pkcs8",format:"pem"}),{mode:0o600});
    execFileSync("openssl",["req","-x509","-new","-key",key,
      "-nodes","-subj","/CN=localhost","-addext","subjectAltName=IP:127.0.0.1","-days","1","-out",cert],
      {stdio:"ignore"});
    const port = createServer().listen(0,"127.0.0.1");
    await once(port,"listening");
    const address = "127.0.0.1:" + port.address().port;
    await new Promise(resolve => port.close(resolve));
    const origin = "https://" + address;
    const service = spawn(server,["serve",...options,"-cert",cert,"-key",key,"-listen",address,"-origin",origin],
      {stdio:["ignore","ignore","inherit"]});
    const closed = once(service,"close");
    const cli = (...args) => execFileSync(native,args,{
      encoding:"utf8",env:{...process.env,TASKLINE_DATA_DIR:join(dir,"workspace"), TASKLINE_RUNTIME_DIR:join(dir,"run")}
    });
    try {
      await expect.poll(async () => {
        try { return (await page.request.get(origin,{timeout:1000})).status(); } catch { return 0; }
      },{timeout:15000}).toEqual(200);
      await page.goto(origin);
      await use({origin, owner, reader, cli, command});
    } finally {
      service.kill("SIGTERM");
      await closed;
      rmSync(dir,{recursive:true,force:true});
    }
  }
});

test.use({launchOptions: {
  executablePath:process.env.CHROMIUM || undefined,
  args:["--ignore-certificate-errors-spki-list=" + pin]
}});

const named = (page, name) => page.getByRole("button",{name,exact:true});
const task = (page, title) => page.getByRole("listitem").filter({hasText:title}).locator("button.row");

async function enter(page, value) {
  await page.getByLabel("Access token").fill(value);
  await named(page,"Sign in").click();
  await expect(page.getByRole("heading",{name:"Open tasks"})).toBeVisible();
}

async function audit(page) {
  const result = await new AccessibilityBuilder({page}).withTags(["wcag2a","wcag2aa","wcag21a","wcag21aa"]).analyze();
  expect(result.violations.map(v => [v.id,v.nodes.map(n => [n.target,n.failureSummary])])).toEqual([]);
}

test("owner uses the real task, contact and reminder commands over HTTPS",async ({page,host}) => {
  const errors = [];
  page.on("pageerror",error => errors.push(error.message));
  const created = JSON.parse(host.cli("task","add","Book a train","--json"));
  await audit(page);
  await enter(page,host.owner);
  await expect(task(page,"Book a train")).toBeVisible();
  await audit(page);
  await named(page,"New group").click();
  await page.getByLabel("Group name").fill("Travel");
  await named(page,"Create group").click();
  await expect(page.getByRole("heading",{name:"Travel"})).toBeVisible();
  await page.getByLabel("New task").fill("Check luggage");
  await page.getByLabel("New task").press("Enter");
  await task(page,"Check luggage").click();
  await audit(page);
  await page.getByLabel("Details",{exact:true}).fill("Pack the blue scarf");
  await page.getByLabel("Due date").fill("2038-05-10");
  await named(page,"Save task").click();
  await expect(page.getByRole("dialog")).toBeHidden();
  await page.getByLabel("Search tasks").fill("scarf");
  await expect(page.getByRole("heading",{name:"Search results"})).toBeVisible();
  await expect(task(page,"Check luggage")).toContainText("Due 2038-05-10");
  await task(page,"Check luggage").click();
  await page.getByLabel("URL").fill("https://example.org/packing");
  await named(page,"Add link").click();
  await expect(page.getByRole("dialog")).toBeHidden();
  await task(page,"Check luggage").click();
  await expect(page.getByRole("link",{name:"https://example.org/packing"})).toBeVisible();
  await named(page,"New contact").click();
  await page.getByLabel("Display name").fill("Example Traveler");
  let attachments = 0;
  let interrupted = false;
  await page.route("**/api/v1/command",async route => {
    const method = route.request().postDataJSON().method;
    if (method === "tasks.add_contact") attachments++;
    if (attachments && !interrupted && method === "changes.list") {
      interrupted = true;
      await route.abort("failed");
    } else await route.continue();
  });
  await named(page,"Create contact").click();
  await expect(page.getByText("Saved. Refresh to see the latest changes.")).toBeVisible();
  await named(page,"Retry").click();
  await expect(page.getByRole("dialog")).toBeHidden();
  await task(page,"Check luggage").click();
  await expect(page.getByText("Example Traveler · collaborator")).toBeVisible();
  expect(attachments).toEqual(1);
  await named(page,"Close").click();
  await named(page,"Inbox").click();
  await task(page,"Book a train").click();
  await page.getByRole("combobox",{name:"Action",exact:true}).selectOption("snooze");
  await page.getByLabel("Local date and time").fill("2038-03-01T10:00");
  await named(page,"Set time").click();
  await expect(page.getByRole("dialog")).toBeHidden();
  await named(page,"Snoozed").click();
  await expect(task(page,"Book a train")).toContainText("Snoozed until");
  const detail = JSON.parse(host.cli("task","show",created.task.id,"--json"));
  expect(detail.snoozed_until).toEqual("2038-03-01T10:00:00Z");
  await named(page,"Complete Book a train").click();
  await expect(task(page,"Book a train")).toBeHidden();
  await named(page,"Completed").click();
  await expect(task(page,"Book a train")).toBeVisible();
  await named(page,"Settings & health").click();
  await expect(page.getByText("No keys configured on this server.")).toBeVisible();
  await expect(page.getByText("No assistance options available.")).toBeVisible();
  await audit(page);
  expect(errors).toEqual([]);
});

test("mobile drafts survive disconnect and repeated delivery uses one receipt",async ({page,host,context}) => {
  await page.setViewportSize({width:375,height:720});
  await enter(page,host.owner);
  const draft = page.getByLabel("New task");
  const text = "Read <b>guide</b>";
  await draft.fill(text);
  await context.setOffline(true);
  await named(page,"Add").click();
  await expect(named(page,"Retry")).toBeVisible();
  await expect(draft).toHaveValue(text);
  await context.setOffline(false);
  let lost = false;
  let waiting = false;
  let resolve;
  const paused = new Promise(done => { resolve = done; });
  await page.route("**/api/v1/command",async route => {
    if (!lost && route.request().postDataJSON().method === "tasks.create") {
      lost = true;
      await route.fetch();
      await route.abort("failed");
    } else if (route.request().postDataJSON().method === "tasks.create") {
      waiting = true;
      await paused;
      await route.continue();
    } else await route.continue();
  });
  await named(page,"Retry").click();
  await expect.poll(() => lost).toEqual(true);
  await expect(named(page,"Retry")).toBeVisible();
  await named(page,"Retry").click();
  await expect.poll(() => waiting).toEqual(true);
  await expect(named(page,"Add")).toBeDisabled();
  await draft.press("Enter");
  resolve();
  await expect(task(page,text)).toHaveCount(1);
  await expect(draft).toHaveValue("");
  await expect(page.locator("b")).toHaveCount(0);
  expect(JSON.parse(host.cli("task","list","--json")).tasks).toHaveLength(1);
  await task(page,text).click();
  await audit(page);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toEqual(true);
  await page.keyboard.press("Escape");
  await named(page,"Lists").click();
  await named(page,"Sign out").click();
  await expect(page.getByLabel("Access token")).toBeVisible();
  expect(await page.evaluate(() => [document.cookie,localStorage.length,sessionStorage.length])).toEqual(["",0,0]);
});

test("reader cannot write and rotation ends access",async ({page,host}) => {
  host.cli("task","add","Private example");
  await enter(page,host.reader);
  await expect(task(page,"Private example")).toBeVisible();
  await expect(page.getByLabel("New task")).toBeHidden();
  await expect(page.getByText("Read only",{exact:false})).toBeVisible();
  await page.reload();
  await expect(task(page,"Private example")).toBeVisible();
  host.command("rotate");
  await named(page,"Refresh").click();
  await expect(page.getByLabel("Access token")).toBeVisible();
  await expect(page.getByText("Private example")).toHaveCount(0);
  expect((await page.request.get(host.origin + "/api/v1/hello")).status()).toEqual(401);
  expect((await page.request.get(host.origin + "/src/main.ts")).status()).toEqual(404);
});


test("failed refresh cannot resubmit a committed capture", async ({page,host}) => {
  await enter(page,host.owner);
  await expect(page.getByText("No tasks in this list.")).toBeVisible();
  let block = true;
  await page.route("**/api/v1/command",async route => {
    if (block && route.request().postDataJSON().method === "changes.list") {
      block = false;
      await route.abort("failed");
    } else await route.continue();
  });
  await page.getByLabel("New task").fill("Confirmed");
  await named(page,"Add").click();
  await expect(page.getByText("Saved. Refresh to see the latest changes.")).toBeVisible();
  await named(page,"Retry").click();
  await expect(task(page,"Confirmed")).toHaveCount(1);
  expect(JSON.parse(host.cli("task","list","--json")).tasks).toHaveLength(1);
});

test("desktop revision conflict preserves both inputs until rotation",async ({page,host}) => {
  const {task:created} = JSON.parse(host.cli("task","add","Before","--json"));
  await enter(page,host.owner);
  await task(page,"Before").click();
  const field = page.getByLabel("Title",{exact:true});
  await field.fill("Web draft");
  host.cli("task","edit",created.id,"--title","Desktop version","--revision",String(created.revision));
  await named(page,"Save task").click();
  await expect(page.getByText(/This changed elsewhere/)).toBeVisible();
  await expect(field).toHaveValue("Web draft");
  expect(JSON.parse(host.cli("task","show",created.id,"--json")).title).toEqual("Desktop version");
  host.command("rotate");
  // A loopback-only browser can reach the owner server without a link to the Internet.
  await page.evaluate(() => Object.defineProperty(navigator, "onLine", {value:false}));
  await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
  await expect(page.getByLabel("Access token")).toBeVisible();
  await expect(page.getByRole("dialog")).toBeHidden();
  await expect(page.locator("body")).not.toContainText("Before");
});

test("links open the canonical task and the feed notices a desktop edit", async ({page,host}) => {
  await page.emulateMedia({colorScheme:"dark"});
  const {task:created} = JSON.parse(host.cli("task","add","Buy tickets","--json"));
  host.cli("task","add","Plan a trip");
  await enter(page,host.owner);
  await task(page,"Plan a trip").click();
  await page.getByLabel("Related task").fill("tickets");
  await named(page,"Find related tasks").click();
  await named(page,"Link to Buy tickets").click();
  await expect(page.getByRole("dialog")).toBeHidden();
  await task(page,"Plan a trip").click();
  await named(page,"Buy tickets").click();
  await expect(page.getByLabel("Title",{exact:true})).toHaveValue("Buy tickets");
  await named(page,"Close").click();
  await audit(page);
  host.cli("task","edit",created.id,"--title","Reserve seats","--revision",String(created.revision));
  // A loopback-only browser can reach the owner server without a link to the Internet.
  await page.evaluate(() => Object.defineProperty(navigator, "onLine", {value:false}));
  await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
  await expect(task(page,"Reserve seats")).toBeVisible();
});

test("related commands cannot discard pending edits",async ({page,host}) => {
  host.cli("task","add","First draft");
  await enter(page,host.owner);
  await task(page,"First draft").click();
  const field = page.getByLabel("Title",{exact:true});
  await field.fill("Second draft");
  await page.getByLabel("URL").fill("https://example.org/");
  await named(page,"Add link").click();
  await expect(page.getByText(/Save your task edits first/)).toBeVisible();
  await named(page,"New contact").click();
  await expect(field).toHaveValue("Second draft");
  await named(page,"Save task").click();
  await expect(task(page,"Second draft")).toBeVisible();
  await task(page,"Second draft").click();
  await expect(page.getByRole("link",{name:"https://example.org/"})).toHaveCount(0);
});

test("capture keeps its visible destination during failed navigation",async ({page,host}) => {
  await enter(page,host.owner);
  await named(page,"New group").click();
  await page.getByLabel("Group name").fill("Travel");
  await named(page,"Create group").click();
  await expect(page.getByRole("heading",{name:"Travel"})).toBeVisible();
  await page.route("**/api/v1/command",route => route.abort("failed"),{times:1});
  await named(page,"Inbox").click();
  await expect(named(page,"Retry")).toBeVisible();
  await expect(page.getByLabel("New task")).toHaveAttribute("placeholder","Add a task to Travel");
  await named(page,"Edit group").click();
  await expect(page.getByLabel("Group name")).toHaveValue("Travel");
  await named(page,"Close").click();
  await page.getByLabel("New task").fill("Check in");
  await named(page,"Add").click();
  await expect(task(page,"Check in")).toContainText("Travel");
});

test("retry cannot bypass edits made after a link request",async ({page,host,context}) => {
  host.cli("task","add","Before");
  await enter(page,host.owner);
  await task(page,"Before").click();
  const field = page.getByLabel("Title",{exact:true});
  await page.getByLabel("URL").fill("https://example.org/");
  await context.setOffline(true);
  await named(page,"Add link").click();
  await expect(named(page,"Retry")).toBeVisible();
  await field.fill("Unsaved");
  await context.setOffline(false);
  await named(page,"Retry").click();
  await expect(page.getByText(/Save your task edits first/)).toBeVisible();
  await expect(field).toHaveValue("Unsaved");
  await field.fill("Before");
  let release;
  const wait = new Promise(done => { release = done; });
  await page.route("**/api/v1/command",async route => {
    await wait;
    await route.continue();
  },{times:1});
  await named(page,"Add link").click();
  await expect(page.locator("form[inert]").filter({has:field})).toHaveCount(1);
  release();
  await expect(page.getByRole("dialog")).toBeHidden();
});

test("browser permissions follow a user gesture and denial has no side effects",async ({page,host}) => {
  await page.evaluate(() => {
    window.requests = 0;
    Object.defineProperty(Notification, "permission", {value:"default", configurable:true});
    Notification.requestPermission = async () => { window.requests++; return "denied"; };
  });
  await enter(page,host.owner);
  await named(page,"Settings & health").click();
  await expect(named(page,"Turn on notifications")).toBeVisible();
  expect(await page.evaluate(() => window.requests)).toEqual(0);
  await named(page,"Turn on notifications").click();
  await expect(page.getByText(/Permission not granted/)).toBeVisible();
  expect(await page.evaluate(() => window.requests)).toEqual(1);
  expect(await page.evaluate(async () => (await navigator.serviceWorker.getRegistrations()).length)).toEqual(0);
  await audit(page);
});

test("browser registers the service worker and checks the current reminder on a click",async ({page,host,context}) => {
  await context.grantPermissions(["notifications"],{origin:host.origin});
  // Supply an in-memory PushManager transport. The actual service worker,
  // HTTPS session and subscription store run against the test installation.
  await page.evaluate(async () => {
    const pair = await crypto.subtle.generateKey({name:"ECDH",namedCurve:"P-256"},true,["deriveBits"]);
    const encode = bytes => btoa(String.fromCharCode(...new Uint8Array(bytes))).replaceAll("+","-").replaceAll("/","_").replace(/=+$/,"");
    const keys = {p256dh:encode(await crypto.subtle.exportKey("raw",pair.publicKey)),auth:encode(crypto.getRandomValues(new Uint8Array(16)))};
    let current;
    PushManager.prototype.subscribe = async options => {
      if (!options.userVisibleOnly || options.applicationServerKey.length !== 65) throw new Error("Missing VAPID key");
      current = {options:{applicationServerKey:options.applicationServerKey.buffer},expirationTime:Date.now()+3600000,
        toJSON:() => ({endpoint:"https://fcm.googleapis.com/fcm/send/browser-fixture",keys}),
        unsubscribe:async () => {current = undefined;return true;}};
      return current;
    };
    PushManager.prototype.getSubscription = async () => current ?? null;
  });
  let tested = 0;
  await page.route("**/api/v1/push", async route => {
    if (route.request().postDataJSON().action === "test") {
      tested++;
      await route.fulfill({json:{active:true}});
    } else await route.continue();
  });
  await enter(page,host.owner);
  await named(page,"Settings & health").click();
  await named(page,"Turn on notifications").click();
  await expect(named(page,"Send test")).toBeVisible();
  await named(page,"Send test").click();
  await expect(page.getByText(/Test sent/)).toBeVisible();
  expect(tested).toEqual(1);
  const worker = context.serviceWorkers().find(w => w.url() === host.origin + "/sw.js");
  expect(worker).toBeTruthy();
  const result = await worker.evaluate(async () => {
    const events = [];
    let opened = "";
    self.registration.showNotification = async (label,opts) => {events.push({label,opts});};
    self.clients.openWindow = async value => {opened = value;};
    const receipt = "f".repeat(32);
    async function fire(kind,props) {
      let work;
      self.dispatchEvent(Object.assign(new Event(kind),props,{waitUntil:promise => {work = promise;}}));
      await work;
    }
    await fire("push",{data:{json:()=>({kind:"reminder",receipt:"https://outside.example"})}});
    for (let i=0;i<2;i++) await fire("push",{data:{json:()=>({kind:"reminder",receipt,title:"PRIVATE",url:"https://outside.example"})}});
    await fire("notificationclick",{notification:{data:events[0].opts.data,close:()=>{}}});
    return {events,opened};
  });
  expect(result.events).toHaveLength(2);
  expect(result.events[0].opts.tag).toEqual(result.events[1].opts.tag);
  expect(JSON.stringify(result.events)).not.toContain("PRIVATE");
  expect(result.opened).toEqual(host.origin + "/#notice=" + "f".repeat(32));
  await named(page,"Turn off notifications").click();
  await expect(named(page,"Turn on notifications")).toBeVisible();
  await context.clearCookies();
  await page.goto(result.opened);
  await page.reload();
  await expect(page.getByLabel("Access token")).toBeVisible();
  await enter(page,host.reader);
  await expect(page.getByText(/reminder is no longer available/)).toBeVisible();
  await expect(page.getByRole("dialog")).toBeHidden();
});

test("opening a task during a delayed refresh keeps the requested identity",async ({page,host}) => {
  host.cli("task","add","Pending refresh","--json");
  await enter(page,host.owner);
  let unblock, signal;
  const held = new Promise(resolve => {unblock = resolve;});
  const started = new Promise(resolve => {signal = resolve;});
  await page.route("**/api/v1/command",async route => {
    if (route.request().postDataJSON().method === "groups.list") {
      signal();
      await held;
    }
    await route.continue();
  });
  await named(page,"Refresh").click();
  await started;
  await task(page,"Pending refresh").click();
  unblock();
  await expect(page.getByRole("dialog")).toBeVisible();
  await expect(page.getByLabel("Title",{exact:true})).toHaveValue("Pending refresh");
});

test("switching lists during a delayed refresh keeps the requested destination",async ({page,host}) => {
  await enter(page,host.owner);
  let unblock, signal;
  const held = new Promise(resolve => {unblock = resolve;});
  const started = new Promise(resolve => {signal = resolve;});
  await page.route("**/api/v1/command",async route => {
    if (route.request().postDataJSON().method === "groups.list") {
      signal();
      await held;
    }
    await route.continue();
  });
  await named(page,"Refresh").click();
  await started;
  await named(page,"Snoozed").click();
  unblock();
  await expect(page.getByRole("heading",{name:"Snoozed",exact:true})).toBeVisible();
});

test("browser removal survives a server refusal and a different role",async ({page,context,host}) => {
  await context.grantPermissions(["notifications"],{origin:host.origin});
  await context.addInitScript(() => {
    const fake = {
      toJSON: () => ({endpoint:"https://fcm.googleapis.com/fcm/send/earlier",keys:{auth:"old",p256dh:"old"}}),
      unsubscribe:async () => {
        if (window.refuseLocal) return false;
        localStorage.setItem("test-removed","yes");
        return true;
      }
    };
    navigator.serviceWorker.getRegistration = async () => ({pushManager:{
      getSubscription:async () => localStorage.getItem("test-removed") ? null : fake
    }});
  });
  await page.route("**/api/v1/push", async route => {
    if (route.request().postDataJSON().action === "remove") await route.fulfill({status:503,json:{}});
    else await route.continue();
  });
  await page.reload();
  await enter(page,host.owner);
  await page.evaluate(() => localStorage.setItem("taskline.push.device",crypto.randomUUID()));
  await named(page,"Sign out").click();
  await expect(page.getByLabel("Access token")).toBeVisible();
  expect(await page.evaluate(() => localStorage.getItem("test-removed"))).toEqual("yes");
  await enter(page,host.owner);
  await context.clearCookies();
  await page.evaluate(() => localStorage.removeItem("test-removed"));
  await page.reload();
  await enter(page,host.reader);
  await page.evaluate(() => {window.refuseLocal = true;});
  await named(page,"Settings & health").click();
  await expect(page.getByText(/earlier subscription may still be active/)).toBeVisible();
  await expect(named(page,"Turn on notifications")).toHaveCount(0);
  await page.evaluate(() => {window.refuseLocal = false;});
  await named(page,"Retry removal").click();
  await expect(named(page,"Turn on notifications")).toBeVisible();
  expect(await page.evaluate(() => localStorage.getItem("test-removed"))).toEqual("yes");
});
