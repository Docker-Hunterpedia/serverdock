#!/usr/bin/env python3
"""Install, open, claim and update each template of the binary through a real ServerDock with
real Docker (plan 0044, E).

  templates-serverdock.py OLD_BINARY NEW_BINARY

OLD_BINARY has the older version of each template ([test] from), NEW_BINARY the current one.
Each template is installed with the old one, then the server is started again with the new
one and the project is updated. Standard library only; it needs `docker` and nothing else.
The server listens on loopback; the app's public port is what is asked.
"""
import base64, hashlib, hmac, http.client, json, os, pathlib, secrets, sqlite3, ssl, struct, subprocess, sys, tempfile, time, tomllib, uuid

ROOT = pathlib.Path(__file__).resolve().parents[2] / "templates"
HTTPS, HTTP = 8443, 8980
USER, PASSWORD = "ci", "templates-throwaway-" + secrets.token_hex(8)
LOGIN, LOGIN_PASSWORD = "owner", secrets.token_hex(16)
SUBNET = "10.233.44.0/24"


class Failed(Exception):
    pass


def docker(*args):
    done = subprocess.run(("docker", *args), capture_output=True, text=True)
    if done.returncode:
        raise Failed(f"docker {args[0]}: {done.stderr.strip()[-600:]}")
    return done.stdout


def must(ok, what):
    if not ok:
        raise Failed(what)


class Panel:
    """A ServerDock server over one data folder, and an admin's session on it."""

    def __init__(self, folder, socket="/var/run/docker.sock"):
        self.folder, self.socket = pathlib.Path(folder), socket
        self.data = self.folder / "data"
        self.child, self.cookie, self.csrf, self.secret, self.fresh = None, "", "", "", 0.0

    def start(self, binary):
        log = open(self.folder / "server.log", "ab")
        self.child = subprocess.Popen(
            (str(binary), "server", "--data", str(self.data), "--control-socket", str(self.folder / "c.sock"),
             "--listen", f"127.0.0.1:{HTTP}", "--https-listen", f"127.0.0.1:{HTTPS}", "--docker-socket", self.socket,
             "--app-subnet", SUBNET,
             # A domain of a test never reaches a certificate authority.
             "--acme-directory", "https://127.0.0.1:1/directory"),
            stdout=log, stderr=log)
        for _ in range(120):
            try:
                self.request("GET", "/api/v1/setup/status")
                return
            except (OSError, http.client.HTTPException):
                must(self.child.poll() is None, "the server stopped while starting")
                time.sleep(0.5)
        raise Failed("the server did not answer")

    def stop(self):
        if self.child:
            self.child.terminate()
            self.child.wait(timeout=60)
            self.child = None

    def request(self, method, path, body=None):
        context = ssl.create_default_context()
        context.check_hostname, context.verify_mode = False, ssl.CERT_NONE  # loopback, self-signed
        headers = {"Origin": f"https://127.0.0.1:{HTTPS}"}
        if body is not None:
            headers["Content-Type"] = "application/json"
        if self.csrf:
            headers["X-SD-CSRF"] = self.csrf
        if self.cookie:
            headers["Cookie"] = self.cookie
        c = http.client.HTTPSConnection("127.0.0.1", HTTPS, context=context, timeout=60)
        try:
            c.request(method, path, None if body is None else json.dumps(body), headers)
            r = c.getresponse()
            raw, status = r.read(4 << 20), r.status
            cookies = [v.split(";", 1)[0] for k, v in r.getheaders() if k.lower() == "set-cookie"]
        finally:
            c.close()
        doc = json.loads(raw) if raw[:1] in (b"{", b"[") else {}
        if status // 100 != 2:
            # Only the API's error code and message, never other content.
            err = doc.get("error") or {}
            raise Failed(f"{path}: {status} {err.get('code', '')}: {err.get('message', '')}")
        if cookies:
            self.cookie = "; ".join(cookies)
        return doc

    def code(self):
        """The next TOTP code that was not used yet."""
        step = max(int(time.time()) // 30, getattr(self, "used", 0) + 1)
        time.sleep(max(0, step * 30 - time.time()))
        self.used = step
        key = base64.b32decode(self.secret + "=" * (-len(self.secret) % 8))
        mac = hmac.new(key, struct.pack(">Q", step), hashlib.sha1).digest()
        o = mac[-1] & 15
        return "%06d" % ((struct.unpack(">I", mac[o:o + 4])[0] & 0x7FFFFFFF) % 1000000)

    def first_run(self):
        token = (self.data / "setup-token").read_text().strip()
        en = self.request("POST", "/api/v1/setup/enroll", {"token": token, "username": USER})
        self.secret = en["secret"].upper().rstrip("=")
        done = self.request("POST", "/api/v1/setup/complete", {"token": token, "enrollment_id": en["enrollment_id"],
                                                               "username": USER, "password": PASSWORD, "code": self.code()})
        self.csrf, self.fresh = done["csrf"], time.time()
        # A job queued in the second the password was set is refused (auth.RefreshJobActor).
        time.sleep(1.1)

    def call(self, action, **input):
        # A sensitive action asks for a code of the last five minutes.
        if time.time() - self.fresh > 200:
            self.request("POST", "/api/v1/auth/reauth", {"code": self.code()})
            self.fresh = time.time()
        doc = self.request("POST", "/api/v1/actions/" + action, input)
        return doc.get("data", doc)

    def one(self, sql, *args):
        db = sqlite3.connect(f"file:{self.data / 'serverdock.db'}?mode=ro", uri=True)
        try:
            return db.execute(sql, args).fetchone()[0]
        finally:
            db.close()


def ask(port, path, login=True, method="GET", body=None, headers=None, host="127.0.0.1"):
    """One request to the app's public port: (status, body)."""
    headers = dict(headers or {})
    if login:
        headers["Authorization"] = "Basic " + base64.b64encode(f"{LOGIN}:{LOGIN_PASSWORD}".encode()).decode()
    c = http.client.HTTPConnection(host, port, timeout=20)
    try:
        c.request(method, path, body, headers)
        r = c.getresponse()
        return r.status, r.read(1 << 20)
    except (OSError, http.client.HTTPException):
        return 0, b""
    finally:
        c.close()


def wait_for(what, seconds, probe):
    deadline = time.time() + seconds
    while True:
        got = probe()
        if got:
            return got
        must(time.time() < deadline, "timed out waiting for " + what)
        time.sleep(3)


def deployed(panel, services):
    """Waits for the newest deploy of each service."""
    for ref in services:
        def done():
            last = panel.call("services.get", service=ref).get("last_deploy") or {}
            state = last.get("status")
            must(state not in ("failed", "cancelled"), f"{ref}: the deploy {state}: {last.get('reason_code', '')}")
            return state == "succeeded"
        wait_for(ref + " to be deployed", 900, done)


def containers(panel, project):
    """The running containers of a project, with where each named volume is mounted."""
    instance = panel.one("SELECT value FROM meta WHERE key = 'install_id'")
    number = panel.one("SELECT id FROM projects WHERE name = ?", project)
    ids = docker("ps", "-q", "--filter", "label=serverdock.instance=" + instance, "--filter", f"label=serverdock.project={number}").split()
    out = []
    for c in json.loads(docker("inspect", *ids)) if ids else []:
        out.append((c["Id"], c["RestartCount"], c["State"]["Running"], {m["Name"]: m["Destination"] for m in c["Mounts"] if m["Type"] == "volume"}))
    return out


def tested(name, meta, older):
    """The images of a template's services, by service, and the digest images.lock has for each."""
    lock = tomllib.loads((ROOT / "images.lock").read_text())["images"]
    images, service = {}, None
    for line in (ROOT / name / "compose.yaml").read_text().splitlines():
        if line.startswith("  ") and not line.startswith("   ") and line.endswith(":"):
            service = line.strip()[:-1]
        elif service and line.strip().startswith("image:"):
            images[service] = line.split("image:", 1)[1].strip()
    for one, tag in (meta.get("test", {}).get("from", {}) if older else {}).items():
        images[one] = images[one].rsplit(":", 1)[0] + ":" + tag
    return {one: lock[image] for one, image in images.items()}


def as_tested(found, want, when):
    """Each running container has exactly a locked digest, and each digest runs."""
    # A container names its image by ID. With Docker's containerd store that is the digest that was pulled; with the
    # older store it is another number, and the image itself says which digest it came from.
    locked, runs = set(want.values()), []
    for c in json.loads(docker("inspect", *[f[0] for f in found])):
        image = json.loads(docker("image", "inspect", c["Image"]))[0]
        runs.append({image["Id"], *(d.rsplit("@", 1)[-1] for d in image.get("RepoDigests") or [])})
    must(all(r & locked for r in runs) and locked <= set().union(*runs), f"{when}: the containers run {[sorted(r) for r in runs]}, images.lock has {sorted(locked)}")


def volumes(found):
    return {name for *_, mounts in found for name in mounts}


def marker(found, value, write):
    for cid, *_, mounts in found:
        for target in mounts.values():
            if write:
                docker("exec", "-u", "0", cid, "sh", "-c", 'echo "$1" > "$2/sd-marker"', "sh", value, target)
            else:
                must(docker("exec", "-u", "0", cid, "cat", target + "/sd-marker").strip() == value, "a marker is gone from " + target)


def steady(panel, project, port, check, login):
    time.sleep(60)
    found = containers(panel, project)
    must(found and all(restarts == 0 and running for _, restarts, running, _ in found), f"{project}: not steady: {[f[1:3] for f in found]}")
    must(ask(port, check["path"], login)[0] == check["status"], project + ": the check fails after 60 s")
    print(docker("stats", "--no-stream", "--format", "{{.Name}} {{.MemUsage}}", *[f[0] for f in found]), end="")
    return found


# ---- Vaultwarden: the order its page asks for ----

# Not a real key: the server stores what the app would have encrypted and never opens it.
VW_KEY = "2." + "|".join(base64.b64encode(b"\0" * n).decode() for n in (16, 32, 32))


def vw_token(port, email, login):
    """What its page asks for first: without mail the answer is the token that register needs."""
    status, body = ask(port, "/identity/accounts/register/send-verification-email", login, "POST", json.dumps({"email": email, "name": "CI"}),
                       {"Content-Type": "application/json", "Accept": "application/json"})
    must(status == 200, f"vaultwarden: asking for an account answers {status}: {body[:200]!r}")
    return json.loads(body)


def vw_register(port, email, token, login):
    body = {"email": email, "kdf": 0, "kdfIterations": 600000, "key": VW_KEY, "masterPasswordHash": base64.b64encode(PASSWORD.encode()).decode(),
            "keys": {"publicKey": base64.b64encode(b"\0" * 32).decode(), "encryptedPrivateKey": VW_KEY}, "emailVerificationToken": token}
    return ask(port, "/identity/accounts/register/finish", login, "POST", json.dumps(body), {"Content-Type": "application/json"})


def vw_closed(port, email, token, login):
    """Refused because sign-up is closed, not for any other reason: the token was good while it was open."""
    status, body = vw_register(port, email, token, login)
    return status == 400 and b"Registration not allowed" in body


def vw_sign_in(port, email, login):
    form = "&".join(f"{k}={v}" for k, v in {
        "grant_type": "password", "username": email.replace("@", "%40"), "scope": "api+offline_access", "client_id": "web",
        "password": base64.b64encode(PASSWORD.encode()).decode().replace("+", "%2B").replace("/", "%2F").replace("=", "%3D"),
        "deviceType": "9", "deviceName": "ci", "deviceIdentifier": str(uuid.uuid4())}.items())
    status, body = ask(port, "/identity/connect/token", login, "POST", form,
                       {"Content-Type": "application/x-www-form-urlencoded", "Bitwarden-Client-Version": "2026.6.0"})  # as every app of Bitwarden does
    return status == 200 and b"access_token" in body


# ---- one template ----

def refuses_published(port):
    """Umami: the password everyone knows is answered with exactly "wrong password"."""
    status, body = ask(port, "/api/auth/login", False, "POST", json.dumps({"username": "admin", "password": "umami"}), {"Content-Type": "application/json"})
    return status == 401 and b"incorrect-username-password" in body


def install(panel, meta, name, port):
    recipe = meta["first_account"]["kind"] == "default_password"
    closed = not recipe and meta["first_account"]["kind"] != "generated"
    https = meta.get("needs", {}).get("https", False)
    web = f"{name}/{meta['web']['service']}"
    extra = {}
    if https:
        extra["domain"] = name + ".example.com"
        if closed:
            extra.update(login_user=LOGIN, login_password=LOGIN_PASSWORD)
    out = panel.call("templates.install", template=name, project=name, deploy=True, **extra)
    if closed and not https:
        panel.call("services.set_login", service=web, username=LOGIN, password=LOGIN_PASSWORD)
        # A claim needs an address the account could have been made at.
        panel.call("domains.add", service=web, name=name + ".example.com")
    if recipe:
        # ServerDock changes the password by itself after the first deploy; only then a port.
        deployed(panel, [s["service"] for s in out["services"]])
        wait_for(name + " to get its own password", 300, lambda: panel.call("templates.status", project=name)["account"] == "claimed")
    panel.call("services.set_public_port", service=web, public_port=port)
    deployed(panel, [s["service"] for s in out["services"]])
    return web, [s["service"] for s in out["services"]], closed


def try_template(panel, old, new, name, meta, port):
    check = meta["check"]
    panel.stop()
    panel.start(old)
    web, services, closed = install(panel, meta, name, port)
    wait_for(name + " to answer", 600, lambda: ask(port, check["path"], closed)[0] == check["status"])
    if closed:
        status = ask(port, check["path"], login=False)[0]
        must(status == 401, f"{name}: without the site login the app answers {status}")
    if meta["first_account"]["kind"] == "default_password":
        must(refuses_published(port), name + ": the published password still works")
    value = secrets.token_hex(8)
    before = containers(panel, name)
    as_tested(before, tested(name, meta, older=True), "after the install")
    must(volumes(before), name + ": no volume is mounted")
    marker(before, value, write=True)

    if name == "vaultwarden":
        # 1: the account, made behind the login, where signing in cannot work.
        status, body = vw_register(port, "first@example.com", vw_token(port, "first@example.com", login=True), login=True)
        must(status == 200, f"vaultwarden: making the account answers {status}: {body[:200]!r}")
        late = {who: vw_token(port, who, login=True) for who in ("second@example.com", "third@example.com", "fourth@example.com")}
    if closed:
        must(panel.call("templates.status", project=name)["account"] == "unclaimed", name + ": not marked")
        # 2: claimed, and the deploy that closes what it closes is over before the login goes.
        panel.call("templates.claimed", project=name)
        deployed(panel, services)
        must(panel.call("templates.status", project=name)["account"] == "claimed", name + ": the claim did not finish")
        if name == "vaultwarden":
            wait_for("vaultwarden to answer", 300, lambda: ask(port, check["path"])[0] == check["status"])
            must(vw_closed(port, "second@example.com", late["second@example.com"], login=True), "vaultwarden: sign-up is not closed after the claim")
        # 3: only now the login goes.
        panel.call("services.remove_login", service=web, username=LOGIN, open_site=True)
        wait_for(name + " to answer without a login", 120, lambda: ask(port, check["path"], login=False)[0] == check["status"])
        if name == "vaultwarden":
            must(vw_sign_in(port, "first@example.com", login=False), "vaultwarden: signing in fails after the login is gone")
            must(vw_closed(port, "third@example.com", late["third@example.com"], login=False), "vaultwarden: anyone can sign up")

    panel.stop()
    panel.start(new)
    plan = panel.call("templates.update_check", project=name)
    must(plan["ok"] and not plan.get("refused"), f"{name}: the update is refused: {plan.get('refused') or plan.get('problems')}")
    out = panel.call("templates.update", project=name, digest=plan["digest"], deploy=True)
    queued = [s["service"] for s in out["services"] if s.get("job")]
    for one in meta.get("test", {}).get("from", {}):
        must(f"{name}/{one}" in queued or one in queued, f"{name}: the update queued no deploy of {one}: {out['services']}")
    deployed(panel, queued)
    wait_for(name + " to answer after the update", 600, lambda: ask(port, check["path"], login=False)[0] == check["status"])
    after = steady(panel, name, port, check, login=False)
    as_tested(after, tested(name, meta, older=False), "after the update")
    must(volumes(after) == volumes(before), f"{name}: other volumes after the update")
    marker(after, value, write=False)
    if meta["first_account"]["kind"] == "default_password":
        must(refuses_published(port), name + ": the published password works after the update")
    if name == "vaultwarden":
        must(vw_sign_in(port, "first@example.com", login=False), "vaultwarden: signing in fails after the update")
        must(vw_closed(port, "fourth@example.com", late["fourth@example.com"], login=False), "vaultwarden: sign-up is not closed after the update")
    for image in sorted({c["Config"]["Image"] for c in json.loads(docker("inspect", *[a[0] for a in after]))}):
        size = docker("image", "inspect", "-f", "{{.Size}}", image).strip()
        print(f"size {name} {image} {int(size) // (1 << 20)} MB")
    print(f"ok {name}")


def main(old, new):
    images = tomllib.loads((ROOT / "images.lock").read_text())["images"]
    embedded = (ROOT / "embed.go").read_text()
    names = sorted(p.name for p in ROOT.iterdir() if p.is_dir() and f"//go:embed {p.name}/" in embedded)
    must(names and images, "no template is in the binary")
    results = []
    with tempfile.TemporaryDirectory(prefix="sdt-") as folder:
        panel = Panel(folder)
        try:
            panel.start(old)
            panel.first_run()
            for i, name in enumerate(names):
                try:
                    meta = tomllib.loads((ROOT / name / "template.toml").read_text())
                    try_template(panel, old, new, name, meta, 18000 + i)
                    results.append(f"ok   {name}")
                except Exception as e:
                    # The next template is still tried.
                    print((pathlib.Path(folder) / "server.log").read_text(errors="replace")[-4000:])
                    results.append(f"FAIL {name}: {type(e).__name__}: {e}")
                    print(results[-1], flush=True)
                remove(panel)
        finally:
            panel.stop()
    print("\n".join(results))
    sys.exit(any(r.startswith("FAIL") for r in results))


def remove(panel):
    """Removes the containers and volumes of this server, so that one template's do not weigh on the next."""
    try:
        label = "label=serverdock.instance=" + panel.one("SELECT value FROM meta WHERE key = 'install_id'")
        panel.stop()
        for kind, ls, rm in (("container", ("ps", "-aq"), ("rm", "-f", "-v")), ("volume", ("volume", "ls", "-q"), ("volume", "rm")),
                             ("network", ("network", "ls", "-q"), ("network", "rm"))):
            found = docker(*ls, "--filter", label).split()
            if found:
                docker(*rm, *found)
    except Exception as e:
        print(f"clean-up: {e}")


def older(folder):
    """Turns a copy of templates/ into the older catalog: the images of [test] from, as version 0."""
    for template in sorted(p for p in pathlib.Path(folder).iterdir() if p.is_dir()):
        meta = (template / "template.toml").read_text()
        data = tomllib.loads(meta)
        file = (template / "compose.yaml").read_text()
        for tag in data.get("test", {}).get("from", {}).values():
            repos = [line.split("image:", 1)[1].strip().rsplit(":", 1)[0] for line in file.splitlines() if line.strip().startswith("image:")]
            # The service that is updated is the web one; a database keeps its image.
            repo = next(r for r in repos if not r.startswith(("postgres", "mysql", "redis")))
            line = next(l for l in file.splitlines() if l.strip().startswith(f"image: {repo}:"))
            file = file.replace(line, line.split("image:")[0] + f"image: {repo}:{tag}")
        (template / "compose.yaml").write_text(file)
        (template / "template.toml").write_text(meta.replace(f'version  = "{data["version"]}"', 'version  = "0"', 1))


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "older":
        older(sys.argv[2])
    elif len(sys.argv) == 3:
        main(sys.argv[1], sys.argv[2])
    else:
        sys.exit(__doc__)
