#!/usr/bin/env python3
"""Check the catalog of templates against the real registries and images (plan 0044, E).

  templates-check.py lock      every tag of images.lock still has its digest
  templates-check.py digests   prints the images.lock lines of tags that have none
  templates-check.py run       lock and digests, then each template with `docker compose`:
                               the current version and the older one of [test] answer
                               their [check]

A template whose images are not locked is not in the binary; here it is tried with the
digests its tags have now. templates-serverdock.py tries the ones in the binary through
ServerDock itself. Standard library only.
"""
import hashlib, json, os, pathlib, secrets, subprocess, sys, time, tomllib, urllib.error, urllib.request

ROOT = pathlib.Path(__file__).resolve().parents[2] / "templates"


def run(*args, env=None):
    return subprocess.run(args, check=True, capture_output=True, text=True, env=env).stdout


def digest_of(image):
    # The digest of a manifest is the hash of its bytes: nothing but the manifest is read.
    raw = subprocess.run(["docker", "buildx", "imagetools", "inspect", "--raw", image], check=True, capture_output=True).stdout
    return "sha256:" + hashlib.sha256(raw).hexdigest()


def named():
    """Every image a template names: the ones of its compose file and of [test] from."""
    out = set()
    for folder in (p for p in ROOT.iterdir() if p.is_dir()):
        meta = tomllib.loads((folder / "template.toml").read_text())
        images = [line.split("image:", 1)[1].strip() for line in (folder / "compose.yaml").read_text().splitlines() if line.strip().startswith("image:")]
        for tag in meta.get("test", {}).get("from", {}).values():
            repo = next(i for i in images if not i.startswith(("postgres:", "mysql:", "redis:"))).rsplit(":", 1)[0]
            out.add(repo + ":" + tag)
        out.update(images)
    return out


def unlocked(images):
    """The digests of the tags that have none yet, printed as lines of images.lock."""
    found = {}
    for image in sorted(named() - set(images)):
        found[image] = digest_of(image)
        print(f'add to templates/images.lock: "{image}" = "{found[image]}"')
    return found


def check_lock(images):
    bad = 0
    for image, digest in images.items():
        got = digest_of(image)
        ok = got == digest
        bad += not ok
        print(f"{'ok' if ok else 'MOVED'} {image} {digest if ok else 'is ' + got + ', locked ' + digest}")
    return bad == 0


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def status(url):
    try:
        with urllib.request.build_opener(NoRedirect).open(url, timeout=10) as r:
            return r.status
    except urllib.error.HTTPError as e:
        return e.code
    except OSError:
        return 0


def environment(meta):
    env = dict(os.environ)
    for v in meta.get("variable", []):
        if v.get("generate"):
            env[v["name"]] = secrets.token_hex(v["generate"])
        elif v.get("from") == "domain":
            env[v["name"]] = "https://app.example.com"
        else:
            env[v["name"]] = v["default"]
    return env


def try_version(folder, meta, images, older):
    name, env = folder.name, environment(meta)
    file = (folder / "compose.yaml").read_text()
    for service, tag in (meta.get("test", {}).get("from", {}) if older else {}).items():
        current = json.loads(run("docker", "compose", "-f", str(folder / "compose.yaml"), "config", "--format", "json", env=env))["services"][service]["image"]
        file = file.replace(current, current.rsplit(":", 1)[0] + ":" + tag)
    path = pathlib.Path(os.environ.get("RUNNER_TEMP", "/tmp")) / f"template-{name}.yaml"
    path.write_text(file)
    compose = ("docker", "compose", "-p", "sd-template-" + name, "-f", str(path))
    config = json.loads(run(*compose, "config", "--format", "json", env=env))
    port = config["services"][meta["web"]["service"]]["ports"][0]["published"]
    url = f"http://127.0.0.1:{port}{meta['check']['path']}"
    label = f"{name} {'older' if older else 'current'}"
    try:
        for image in sorted(s["image"] for s in config["services"].values()):
            run("docker", "pull", "-q", f"{image}@{images[image]}")
            run("docker", "tag", f"{image}@{images[image]}", image)
        run(*compose, "up", "-d", "--wait", "--wait-timeout", "300", env=env)
        deadline = time.time() + 300
        while (got := status(url)) != meta["check"]["status"]:
            if time.time() > deadline:
                raise SystemExit(f"FAIL {label}: {meta['check']['path']} answers {got}, not {meta['check']['status']}")
            time.sleep(3)
        time.sleep(60)
        ids = run(*compose, "ps", "-q", env=env).split()
        restarts = run("docker", "inspect", "-f", "{{.RestartCount}} {{.State.Running}}", *ids).split("\n")
        if any(line and line != "0 true" for line in restarts) or status(url) != meta["check"]["status"]:
            raise SystemExit(f"FAIL {label}: not steady after 60 s: {restarts}")
        print(f"ok {label}")
        print(run("docker", "stats", "--no-stream", "--format", "{{.Name}} {{.MemUsage}}", *ids), end="")
    except (subprocess.CalledProcessError, SystemExit):
        print(subprocess.run((*compose, "logs", "--tail", "80"), capture_output=True, text=True, env=env).stdout)
        raise
    finally:
        subprocess.run((*compose, "down", "-v", "--remove-orphans"), capture_output=True, env=env)


def main(mode):
    images = tomllib.loads((ROOT / "images.lock").read_text())["images"]
    if mode != "digests" and not check_lock(images):
        return 1
    if mode != "lock":
        images = {**images, **unlocked(images)}
    if mode == "run":
        for folder in sorted(p for p in ROOT.iterdir() if p.is_dir()):
            meta = tomllib.loads((folder / "template.toml").read_text())
            try_version(folder, meta, images, older=True)
            try_version(folder, meta, images, older=False)
    return 0


if __name__ == "__main__":
    if len(sys.argv) != 2 or sys.argv[1] not in ("lock", "digests", "run"):
        sys.exit(__doc__)
    sys.exit(main(sys.argv[1]))
