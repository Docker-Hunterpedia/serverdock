# 11 — Moving from Dokploy and Coolify: what was tried

Run on 2026-12-29 for plan [0056](../plans/0056-guest-install-and-check-step.md) (step B0) and plan [0058](../plans/0058-switch-and-finish.md). AI-run, not yet confirmed by the maintainer.

Everything marked YES or NO was seen in a lab. What comes only from reading a program's source says so. What was not tried says NOT TESTED.

## Short answer

- **The way works.** Our route file in the old proxy's folder wins over the old route on Dokploy and on Coolify, asks for no new certificate and survives every action that was tried.
- **Dokploy can delete a stopped app.** Its nightly cleanup is on by default. A Git app scaled to 0 could not start again, because its image was gone. A stopped Compose app was gone too. Data volumes stayed.
- **On Coolify the proxy cannot be stopped while Coolify runs.** Coolify started it again after 8 seconds.
- **The timer of Dokploy does less than plan 0056 says.** It starts the proxy only after a *failed* start, never after a clean stop.
- **Every old Dokploy app can read the old proxy's whole configuration**, with the password hashes in it.
- **Sign-in rules can hide** in hand-made proxy files and in the proxy's start settings. The records do not know them.
- **A Redis copy can be empty without an error.** `dump.rdb` is ignored when the server starts with `appendonly yes`.

## The lab

| Part | What |
|---|---|
| Machine | Throwaway system containers (Ubuntu 24.04, systemd inside, privileged), called `move-*`. All removed afterwards |
| Dokploy | v0.32.1, image digest `sha256:3e16e49fa2ab…`, Traefik 3.8.3, Postgres 16.16, Docker 28.5.0 |
| Old Dokploy | v0.27.0, then updated by the panel to v0.32.1 |
| Coolify | 4.7.13, Traefik image `traefik:v3.8`, Postgres 15, Docker 29.10.2 |
| Certificates | Pebble, a test authority, on its own address in the lab. Its own test CA |
| Names | `web`, `code`, `stack`, `svc` under `lab.test` and `example.com`, answered only by a test DNS server |

Install scripts, read before use:

| Script | sha256 |
|---|---|
| `https://dokploy.com/install.sh` | `03f7cfb2e445f474b22add2df3564cb2f177d4f01fcec1a3a9575b679c803a3a` |
| `https://cdn.coollabs.io/coolify/install.sh` | `e882a112d2273794fc25672737ccc1ee8a52079e6a864b503593ca7214324b3a` |

```bash
DOKPLOY_VERSION=v0.32.1 ADVERTISE_ADDR=<lab address> ENDPOINT_MODE=dnsrr bash dokploy.sh
AUTOUPDATE=false ROOT_USERNAME=… ROOT_USER_EMAIL=… ROOT_USER_PASSWORD=… bash coolify.sh 4.7.13
```

### What this lab cannot prove

- **The firewall of a real machine.** ufw and nftables ran inside a container with its own network.
- **A reboot of a whole machine.** "Reboot" here means: systemd shuts the container down, then it starts again. The kernel keeps running.
- **arm64.** All was amd64.
- **IPv6.** The kernel has none.
- **Swarm service addresses (VIP).** The kernel has no IP_VS. So Dokploy ran with its installer's own option `dnsrr`, and every app and database too. A normal Dokploy uses VIPs.
- **cgroup v2.** The lab has v1. This touches the fields of D15 and the memory numbers.

### Changes made only for the lab

- Test authority in Dokploy, in `/etc/dokploy/traefik/traefik.yml` under `certificatesResolvers.letsencrypt.acme`: `caServer: https://<pebble>:14000/dir` and `caCertificates: [/etc/dokploy/traefik/dynamic/lab-ca.pem]`, then `docker restart dokploy-traefik`.
- The same in Coolify, saved through its API (`PUT /api/v1/servers/<uuid>/proxy/configuration`): `--certificatesresolvers.letsencrypt.acme.caserver=…` and `…acme.cacertificates=/traefik/lab-ca.pem`.
- Coolify's web server needs IPv6 (`listen [::]:8080`). That line was taken out inside its container.
- Dokploy v0.27.0 needs `dokploy-redis`, which today's install script no longer makes. It was made by hand.
- The network of the lab opens TLS on the way out. Dokploy got the extra CA by environment. Nixpacks could not get it.

### Two things that went wrong

- **One call towards a real authority.** On the v0.27.0 machine Dokploy had written `traefik.yml` again and the test address was lost. Traefik tried twice to read the directory of Let's Encrypt for `old.example.com`. Both failed on TLS. No account and no order were made there. The setting was put back.
- **The shared disk was full for about two minutes** during a memory test. The old Dokploy machine was removed at once to free it.

## Answers

| Nr | Question | Answer |
|---|---|---|
| Setup | Test certificates | YES |
| D0 | Dokploy installs and fills | YES, but the Nixpacks app is NOT TESTED running: its download was refused (`github.com`, certificate not known inside the build) |
| D1 | One node, proxy, timer | YES |
| D2 | Labels | YES, only on the container part of the service. NO on v0.27.0: no labels at all until the app is deployed again |
| D3 | Values in Docker | YES, the deployed ones. Build arguments are in the image history only |
| D4 | Records without a password, read only | YES |
| D5 | Files and volumes | YES |
| D6 | Can apps read the proxy's settings? | YES, they can. Bad news |
| D7 | Proxy reaches our door | YES. With ufw one rule is needed. The plan's lookup of the address is wrong |
| D8 | Our route wins | YES. Up to 2.3 s, not under 2 s |
| D9 | Route survives | YES, all ten |
| D10 | Copied certificate, later automatic | YES |
| D11 | Host reaches outside apps | YES on `docker_gwbridge`, also after the reboot. NO on the overlay address. The address changes |
| D12 | Stop and gap | YES for the gap. NO for "the timer starts it again after a clean stop" |
| D13 | Copy of a volume | YES |
| D14 | Database copies | YES |
| D15 | Is Swarm the only thing refused? | NO, also `Isolation: default` |
| D16 | Memory | YES |
| D17 | Can a sign-in rule hide? | YES, on both |
| D18 | Visitor's real address | YES on IPv4. IPv6 NOT TESTED |
| D19 | Address of the stopped proxy | Another app gets it: YES. Taking it on purpose: NOT TESTED |
| D20 | Route helper without rights | YES, no capability needed |
| E1 | Does the cleanup hurt stopped apps? | YES, on Dokploy |
| E2 | Loading the dumps | YES for Postgres and MongoDB. MySQL only as root. Redis NO with `appendonly yes` |
| E3 | 2 GB and 1 GB | YES on Coolify. On Dokploy only the idle panel |
| E4 | Finish, then give everything back | YES |
| E5 | App at 0 stays at 0 | YES on Dokploy. On Coolify NOT TESTED |
| E6 | Proxy also on `bridge` | Works, but the address and the network change |
| E7 | `CF-Connecting-IP` | It passes unchanged: anyone can write it |
| W4 | Old proxy to a new server with TLS checking | YES |
| C0 | Coolify installs and fills | YES. There is no `coolify-realtime` container |
| C1 | Labels, names, volumes | YES, with other names than the plan |
| C2 | Locked variables | YES |
| C3 | Records | YES |
| C4 | Route file | YES. The name `host.docker.internal` leads to another address: NO |
| C5 | Route survives | YES for deploy, domain, restart, save, reboot. Update NOT TESTED |
| C6 | Who starts the proxy | Coolify, after 8 s. With Coolify stopped nobody |
| C7 | Certificates, outside apps | YES |
| C8 | Copies | YES |

## What this changes in the plans

| Seen | Change |
|---|---|
| D2: an older Dokploy has no labels | 0056: "Project not known", or names from the records |
| D6: proxy settings are open to every old app | 0058: no secret in the route file. The report should say it to the person |
| D7: the address is not under the container's name | 0056: look in `docker network inspect docker_gwbridge` under `.Containers["<full container id>"]` |
| D7, D19: an app may own the address the proxy had | 0058: ask for the proxy's address again after every start of it. The address alone is a weak proof |
| D8: up to 2.3 s | 0056 and 0058: wait up to 5 s before "not active" |
| D11: addresses change at a reboot | 0058: look the address up again, never store it |
| D12: the timer | 0056: correct the expectation. 0058: still switch the timer off. After a failed start it takes port 80 within 2 s, for example while ServerDock restarts |
| D12: an open download holds the stop for 10 s | 0058: `docker stop -t 2`, gap about 3 s |
| D15: `Isolation` | 0056: allow the value `default` |
| D17: hidden rules | 0058: before a switch ask the old route itself for an answer without a password, and read every proxy file and the static settings. "Not in the records" is not "no rule" |
| D18, E7 | 0058: trust only the last address in `X-Forwarded-For`. Never `CF-Connecting-IP` from the old proxy |
| E1: cleanup deletes images and Compose containers | 0056 and 0058: before an old app is stopped, turn the cleanup off in the old panel. Otherwise there may be no way back after 23:50 |
| E1: a stopped proxy stops half of the cleanup | 0058: after the finish the containers are safe, images without a container are not |
| E2: Redis | 0057: start without `appendonly`, load, then `CONFIG SET appendonly yes`, and count the keys |
| E2: MySQL | 0057: a dump with a view or procedure of `root` cannot be loaded by the app's own user |
| E6 | 0058: read the proxy's networks at the time of the switch. Its way to the host may be `bridge` |
| C4 | 0056: use the gateway of the network `coolify`. Do not use `host.docker.internal` |
| C6 | 0058: on Coolify the finish stops `coolify` first, then `coolify-proxy` |
| C-E1: "Stop" in Coolify removes the containers | 0056 and 0058: stop with Docker, not with the panel. With "delete unused volumes" on, the data goes with it |
| Coolify answers 503 for unknown names, and our dead door gives 502 | 0058: check for our own answer, not only for "not 404" |
| `ServerDock` beside a panel | 0056: `--listen` alone is not enough. Without `--https-listen` it stops with `listen tcp :443: bind: address already in use` |
| `domains.add` refuses names under `.test` | tests must use `example.com` names |

## Dokploy, one by one

Words used below: `$WEB` is the service name, `task X` gives the running container of a service, `D=/etc/dokploy/traefik/dynamic`.

### D0 — Install and fill: YES

Services `dokploy`, `dokploy-postgres` and the container `dokploy-traefik` ran. Names have the form `<name>-<6 characters>`. `dokploy-redis` does not exist any more.
`git://` addresses are refused by Dokploy, so the Git apps came from a small HTTP Git server.

### D1 — What runs: YES

```bash
docker node ls -q | wc -l                                       # 1
docker inspect dokploy-traefik --format '{{.HostConfig.RestartPolicy.Name}}'   # always
systemctl is-enabled dokploy-traefik.timer dokploy-traefik.service             # enabled enabled
systemctl cat dokploy-traefik.service
```

Ports 80 and 443 TCP, 443 UDP. Network `dokploy-network`. The timer runs every minute. Its service does nothing when `.State.Error` is empty.
Static settings: `api.insecure: true`; the entry point `websecure` has `tls.certResolver: letsencrypt` for all routers.

### D2 — Labels: YES, with differences

```bash
docker service inspect "$WEB" | jq '.[0].Spec | .Labels, .TaskTemplate.ContainerSpec.Labels'
```

The first is `{}`. The second has `dokploy.application`, `dokploy.application.id`, `dokploy.environment`, `dokploy.environment.id`, `dokploy.organization.id`, `dokploy.project`, `dokploy.project.id`. Databases use `dokploy.application` too. `dokploy.service` is only on Compose containers.

v0.27.0: the labels are `null`. After the update to v0.32.1 still `null`. After one deploy all seven are there. (Source, read only: the labels are in v0.31.0 and not in v0.30.10.)

### D3 — Values in Docker: YES

```bash
docker inspect "$(task "$WEB")" --format '{{range .Config.Env}}{{println .}}{{end}}' | grep -c …
```

Plain value 1, filled-in project value 1, open references 0. After a change in the panel without a deploy, Docker still has the old value. The records have the new one. The build argument is not in the environment, but in two layers of `docker history`.

### D4 — Records: YES

```bash
docker exec "$(task dokploy-postgres)" psql -X -At -v ON_ERROR_STOP=1 -U dokploy -d dokploy -c 'select 1'
psql … -c 'begin read only; create table x(i int)'   # cannot execute CREATE TABLE in a read-only transaction
psql … -c 'select count(*), max(created_at) from drizzle.__drizzle_migrations'   # 229|1798194426675
```

No password is asked (`local all all trust`). 540 columns. The table is called `redirect`, not `redirects`; its columns were not written down, because the plan's query asks for the wrong name.
Encrypted (`enc:v1:`): the variables of an app. **In plain text:** basic-auth passwords, database passwords, commands of schedules, content of file mounts.

Columns the plan needs:

- `project` (7): assignedTo, createdAt, description, env, name, organizationId, projectId
- `environment` (8): assignedTo, createdAt, description, env, environmentId, isDefault, name, projectId
- `application` (113): appName, applicationId, applicationStatus, args, assignedTo, autoDeploy, azureDevopsBranch, azureDevopsBuildPath, azureDevopsId, azureDevopsProject, azureDevopsRepository, bitbucketBranch, bitbucketBuildPath, bitbucketId, bitbucketOwner, bitbucketRepository, bitbucketRepositorySlug, branch, buildArgs, buildPath, buildRegistryId, buildSecrets, buildServerId, buildType, certificateType, cleanCache, command, cpuLimit, cpuReservation, createEnvFile, createdAt, customGitBranch, customGitBuildPath, customGitSSHKeyId, customGitUrl, description, detachDokployNetwork, dockerBuildStage, dockerContextPath, dockerImage, dockerfile, dropBuildPath, enableSubmodules, endpointSpecSwarm, env, environmentId, giteaBranch, giteaBuildPath, giteaId, giteaOwner, giteaRepository, githubId, gitlabBranch, gitlabBuildPath, gitlabId, gitlabOwner, gitlabPathNamespace, gitlabProjectId, gitlabRepository, healthCheckSwarm, herokuVersion, icon, isPreviewDeploymentsActive, isStaticSpa, labelsSwarm, logDriverSwarm, memoryLimit, memoryReservation, modeSwarm, name, networkIds, networkSwarm, owner, password, placementSwarm, previewBuildArgs, previewBuildSecrets, previewCustomCertResolver, previewEnv, previewForwardAuthEnabled, previewHttps, previewIsolatedVolumes, previewLabels, previewLimit, previewPath, previewPort, previewRequireCollaboratorPermissions, previewWildcard, publishDirectory, railpackVersion, refreshToken, registryId, registryUrl, replicas, repository, resourceLimitsOverride, restartPolicySwarm, rollbackActive, rollbackConfigSwarm, rollbackRegistryId, serverId, shmSize, sourceType, ssoAllowedEmailDomains, ssoAllowedEmails, ssoAllowedGroups, stopGracePeriodSwarm, triggerTags, triggerType, ulimitsSwarm, updateConfigSwarm, username, watchPaths
- `compose` (58): appName, assignedTo, autoDeploy, azureDevopsBranch, azureDevopsId, azureDevopsProject, azureDevopsRepository, bitbucketBranch, bitbucketId, bitbucketOwner, bitbucketRepository, bitbucketRepositorySlug, branch, command, composeFile, composeId, composePath, composeStatus, composeType, createEnvFile, createdAt, customGitBranch, customGitSSHKeyId, customGitUrl, description, enableSubmodules, env, environmentId, giteaBranch, giteaId, giteaOwner, giteaRepository, githubId, gitlabBranch, gitlabId, gitlabOwner, gitlabPathNamespace, gitlabProjectId, gitlabRepository, icon, isolatedDeployment, isolatedDeploymentsVolume, name, overrideCpuLimit, overrideMemoryLimit, owner, pullImages, randomize, refreshToken, repository, resourceLimitsOverride, serverId, serviceNetworks, sourceType, suffix, triggerTags, triggerType, watchPaths
- `domain` (20): applicationId, certificateType, composeId, createdAt, customCertResolver, customEntrypoint, domainId, domainType, enabled, forwardAuthEnabled, host, https, internalPath, middlewares, path, port, previewDeploymentId, serviceName, stripPath, uniqueConfigKey
- `mount` (16): applicationId, composeId, content, filePath, hostPath, libsqlId, mariadbId, mongoId, mountId, mountPath, mysqlId, postgresId, redisId, serviceType, type, volumeName
- `port` (6): applicationId, portId, protocol, publishMode, publishedPort, targetPort
- `security` (5): applicationId, createdAt, password, securityId, username
- `schedule` (22): appName, applicationId, command, composeId, createdAt, cronExpression, enabled, libsqlId, mariadbId, mongoId, mysqlId, name, organizationId, postgresId, redisId, scheduleId, scheduleType, script, serverId, serviceName, shellType, timezone
- `backup` (21): appName, backupId, backupType, composeId, customName, database, databaseType, destinationId, enabled, includeEncryptionKey, keepLatestCount, libsqlId, mariadbId, metadata, mongoId, mysqlId, postgresId, prefix, schedule, serviceName, userId
- `destination` (13): accessKey, additionalFlags, bucket, createdAt, destinationId, encryptionEnabled, encryptionKey, endpoint, name, organizationId, provider, region, secretAccessKey
- `registry` (9): createdAt, imagePrefix, organizationId, password, registryId, registryName, registryUrl, selfHosted, username
- `postgres` (38): appName, applicationStatus, args, assignedTo, command, cpuLimit, cpuReservation, createdAt, databaseName, databasePassword, databaseUser, description, detachDokployNetwork, dockerImage, endpointSpecSwarm, env, environmentId, externalPort, healthCheckSwarm, labelsSwarm, logDriverSwarm, memoryLimit, memoryReservation, modeSwarm, name, networkIds, networkSwarm, placementSwarm, postgresId, replicas, resourceLimitsOverride, restartPolicySwarm, rollbackConfigSwarm, serverId, shmSize, stopGracePeriodSwarm, ulimitsSwarm, updateConfigSwarm

### D5 — Files and volumes: YES

`acme.json` is `600 root`, the folder `755`, the other files `644`. So any user of the server can read `middlewares.yml` and the app files with password hashes.
Volumes: `<service>-data`, for Compose `<app>_<volume>`. MongoDB also has a volume without a name.

| Database | Variables |
|---|---|
| Postgres | `POSTGRES_DB`, `POSTGRES_USER`, `POSTGRES_PASSWORD` |
| MySQL | `MYSQL_DATABASE`, `MYSQL_USER`, `MYSQL_PASSWORD`, `MYSQL_ROOT_PASSWORD` |
| MariaDB | the same with `MARIADB_` |
| MongoDB | `MONGO_INITDB_ROOT_USERNAME`, `MONGO_INITDB_ROOT_PASSWORD` |
| Redis | `REDIS_PASSWORD`, and the password also in the command |

### D6 — Priorities, and who can read them: YES

```bash
docker exec dokploy-traefik wget -qO- http://127.0.0.1:8080/api/http/routers
docker exec "$(task "$WEB")" curl -s http://dokploy-traefik:8080/api/http/middlewares
```

Priorities of apps are 20 to 22, the length of the rule. The second call, from an ordinary app, returns everything, with user names and bcrypt hashes. From the server's address: no answer, as long as the dashboard is off.

### D7 — The door: YES

A small listener on the gateway of `docker_gwbridge` (`172.18.0.1:7081`).

```bash
docker exec dokploy-traefik wget -qO- -T 5 http://172.18.0.1:7081/
ufw allow in on docker_gwbridge to any port 7081 proto tcp
```

| State | Answer |
|---|---|
| no firewall | yes, from `172.18.0.5` |
| from the server's own address | no |
| ufw on | blocked. The old apps on 443 still answer |
| ufw on, with the rule | yes |
| nftables like plan 0050 | yes |

The entry in `docker_gwbridge` is called `gateway_<sandbox id>`. The right way:

```bash
docker network inspect docker_gwbridge | jq -r --arg i "$(docker inspect dokploy-traefik --format '{{.Id}}')" '.[0].Containers[$i].IPv4Address'
```

A Compose container with its own bridge network has no address there.

### D8 — Our route wins: YES

The file: one router on `websecure` with `priority: 1000000` and `tls: {}`, one on `web` that sends to HTTPS and leaves `/.well-known/acme-challenge/` out, one service.

| | `web` (route in a file) | `stack` (route in labels) |
|---|---|---|
| active after | 2.26 s | 1.33 s |
| certificate | the same serial | the same serial |
| new orders | none | none |
| file removed | old app back | old app back |

Host is right, `X-Forwarded-Proto` is `https`, a made-up `X-Forwarded-For` is dropped. **While our file is there the old basic auth is not asked.**

### D9 — It survives: YES

After each step the file had the same checksum and the route gave our answer.

| Step | Time without our answer |
|---|---|
| deploy, add domain, delete domain, change basic auth, deploy `stack` | 0 s |
| "Reload Traefik" | 1.4 s |
| dashboard on and off (proxy is made new) | 7.2 s |
| save the proxy's environment (made new) | 7.8 s |
| `docker restart dokploy-traefik` | 2.3 s |
| update v0.27.0 to v0.32.1 by the panel | the proxy container was not touched. 6.0 s were seen, but the lab also restarted the proxy in that time |
| restart Docker, reboot | back by itself, address changed |

"Deploy" on an app that was scaled to 0 starts it again. So automatic deploys have to be off.

### D10 — Certificates: YES

```bash
jq -r '…Certificates[]|select(.domain.main==$h).certificate' acme.json | base64 -d
```

The resolver is called `letsencrypt`. Chain of two, key as `BEGIN PRIVATE KEY`, the pair fits. After `certificates.add` and `domains.use_certificate`, ServerDock on 8443 and Dokploy on 443 gave the same serial `56C2A3ADD3C066AD`. After the finish `domains.use_automatic` got a new one, `2779DECFE82C05AE`, within 25 s.

### D11 — Outside apps from the host: YES

| Address | Before | Proxy stopped | After the reboot |
|---|---|---|---|
| `web` on `docker_gwbridge` | 200 | 200 | 200, new address (`.13`, then `.5`) |
| `web` on the overlay | 403 | not tried | not tried |
| `stack` on its bridge networks | 200 | not tried | the containers did not start by themselves: their Compose text has no restart policy |

The 403 on the overlay did not come from the app, which answers 200. Probably it came from the lab's outgoing gateway, because the host has no way into that network. On a normal server expect no answer.

### D12 — The finish: the timer works in another way

```bash
docker update --restart=no dokploy-traefik; docker stop dokploy-traefik
```

- After a clean stop the timer ran and did nothing. Still stopped after 75 s.
- After a start that failed because port 80 was taken, the timer started the proxy 2 s after the port was free. The policy was `no`.
- With the timer off it was still stopped after 3 minutes and a reboot.

| Stop | Gap | Gap with an open download |
|---|---|---|
| `docker stop` | 0.65 s | 10.8 s |
| `docker stop -t 2` | 0.85 s | 2.97 s |

The download is cut in both cases.

### D13 — Copy of a volume: YES

```bash
docker service scale "$MARIA"=0
docker run --rm --network none -v "$V":/from:ro -v lab-copy:/to alpine:3.22 sh -c 'tar -C /from --numeric-owner -cf - . | tar -C /to --numeric-owner -xpf -'
```

After `scale` returned, the ended container was still there for some seconds. All 213 entries had the same name, size, owner and rights. MariaDB 11.4 started from the copy: 500 rows, `CHECK TABLE` OK, no error in the log. The original ran again.

### D14 — Database copies: YES

`pg_dump -Fc` needs no password. `mongodump` is in the image. MariaDB's image has `mariadb-dump` and no `mysqldump`. Redis: `appendonly no`, `SAVE` writes `dump.rdb`.

### D15 — What the adoption check refuses

The real `judgeContainer` was run on the lab's containers. Swarm containers: refused for the Swarm labels **and for `Isolation: default`**. Compose containers: nothing refused.

### D16 — Memory: YES

Before: `dokploy` 216 MB, `dokploy-postgres` 129 MB, `dokploy-traefik` 24 MB. ServerDock with one app after 4 minutes: 63.5 MB resident, of it 18.8 MB its own data.

### D17 — Hidden rules: YES

By hand: `forwardAuth` and `ipAllowList` in the file of `web`; basic auth on the entry point in `traefik.yml`.

| | Records | Labels | Folder | `traefik.yml` | Traefik's API |
|---|---|---|---|---|---|
| rule in the file of `web` | no | no | yes | no | yes |
| rule on the entry point | no | no | its definition | **yes** | yes, on every router |

`code` had no rule in the panel and answered 401. A deploy and a new domain kept the hand-made lines. The rule on the entry point also holds for our own router.

### D18 and E7 — The visitor's address: YES on IPv4

A call from another machine with made-up `X-Forwarded-For`, `X-Real-Ip`, `Forwarded` and `CF-Connecting-IP`:

| Setting | `X-Forwarded-For` at our door |
|---|---|
| default | only the real address |
| `forwardedHeaders.insecure: true` | made-up first, real last. `X-Forwarded-Proto` is made up too |
| `trustedIPs` with the caller | made-up first, real last |

`CF-Connecting-IP` and `Forwarded` came through unchanged in every case. A call from the server itself shows `172.18.0.1`, an app on `dokploy-network` its own address there.
Our file cannot see which setting is on: `traefik.yml` has to be read.

### D19 — The proxy's old address: partly

```bash
docker stop -t 2 dokploy-traefik; docker service create … nginx:1.27-alpine; docker start dokploy-traefik
```

The proxy had `172.18.0.5`. The new app got `172.18.0.5`. The proxy came back with `172.18.0.6`. So "this address is the proxy" is only true at the time it is looked up.
**NOT TESTED:** whether an app can take the address on purpose while the proxy runs. That half was not run. Rule R2 of plan 0058 stays open. Until then treat the address alone as no proof.

### D20 — The route helper: YES

```bash
docker run --rm --network none --read-only --cap-drop ALL --security-opt no-new-privileges -v /etc/dokploy/traefik/dynamic:/d alpine:3.22 …
```

As uid 0 with no capability: write, sync, rename, remove and reading `acme.json` all work. With `:ro` only reading works. As uid 65534 nothing works. A file of another owner with `600` cannot be read; that would need `DAC_READ_SEARCH`.

### E1 — Dokploy's cleanup: it hurts

It is on by default (`enableDockerCleanup` = `t`), at 23:50. The lab started the same commands with `settings.cleanAll`: container prune, `image prune --all`, builder prune, `system prune --all`. No volume prune.

| | Proxy runs | Proxy stopped |
|---|---|---|
| Git app at 0 | image gone. `No such image`, does not start | image stayed |
| stopped Compose containers | gone | stayed |
| container never started | gone | stayed |
| volumes | stayed | stayed |

With the proxy stopped, the container and system prune are skipped. `image prune --all` still runs. The Git app's image stayed, probably because its ended container was still there. Do not build on it. A deploy from the panel brought both apps back in 7 s, as long as the Git source is there.

### E2 — Loading the dumps

| | Result |
|---|---|
| Postgres, `pg_restore` | YES: 500 rows, sequence, 2 indexes |
| MySQL as root | YES: rows, view, procedure |
| MySQL as the app's user | NO: `ERROR 1227 … SYSTEM_USER` |
| MongoDB, `mongorestore` | YES: 3 documents, 2 indexes |
| Redis, `dump.rdb` and `appendonly yes` | **NO: 0 keys, no error** |
| Redis without `appendonly` | YES: 3 keys |

### E3 — Small machines

"Left" is the limit minus what cannot be freed. No swap. Coolify without running apps:

| | 2 GB | 1 GB |
|---|---|---|
| Coolify idle | 1421 MB | 381 MB |
| and ServerDock | 1394 MB | 365 MB |
| and one copy with Postgres, 300 000 rows | 1365 MB | 235 MB |

When the copy sorted with a lot of memory on 1 GB, the kernel ended the `postgres` process of the copy. The panel, its database, the proxy and ServerDock kept running.
Dokploy v0.32.1 with one small app: 1644 MB left of 2 GB, 616 MB of 1 GB. With ServerDock and a copy beside it: NOT TESTED, the disk was full.

### E4 — Finish and give back: YES

Order: timer and service off, `dokploy` to 0, policy `no`, `docker stop -t 2` for the proxy, ServerDock on 80 and 443, `dokploy-postgres` to 0. ServerDock answered 0.7 s after the proxy stopped.
Back: policy `always`, start the proxy (old route after 1.6 s), timer on, `dokploy-postgres` to 1, `dokploy` to 1 (panel after 7 s). All five old routes answered with their old certificates.
A deploy right after that showed no error in the app's state (`done`). The newest deploy in the list said `error`; the lab did not look for the reason, and a later deploy worked.

### E5 — An app at 0: YES

`web` stayed at 0 after making Dokploy new, after restarting Docker and after the reboot; the app on the older machine stayed at 0 through a second run of the update. Compose containers without a restart policy did not come back after a Docker restart.

### E6 — The proxy also on `bridge`

```bash
docker network connect bridge dokploy-traefik
```

The entry in `docker_gwbridge` is gone and the proxy calls our door from `172.17.0.2`. The route still answers, also after the panel made the proxy new. A rule only for `docker_gwbridge` in ufw is then not enough: with it the route did not answer.

### W4 — To a new server with TLS

`serversTransports` with `serverName` and `rootCAs` in our file, target `https://<address>`:

| New server's certificate | Visitor gets |
|---|---|
| right | 200. The new server sees the old server as caller and the visitor in `X-Forwarded-For` |
| no `serverName` set | 500 |
| for another name | 500, `certificate is valid for other.example.com` |
| authority not known | 500, `signed by unknown authority` |
| nobody listens | 502 |

So `serverName` is needed. Checking stays on. A wrong certificate gives 500 and never the new app.

## Coolify, one by one

`$W`, `$CO`, `$SVC`, `$MA` are the uuids of the app, the Git app, the service and MariaDB.

### C0 — Install and fill: YES

Containers: `coolify`, `coolify-db`, `coolify-redis`, `coolify-proxy`, `coolify-proxy-error-pages`, `coolify-sentinel`. The realtime part is now inside `coolify` (ports 6001 and 6002). The proxy starts by itself during the install. It publishes 80, 443 and **8080**.
The API is off at first.

### C1 — Labels, names, volumes: YES

Apps: `coolify.managed`, `coolify.type=application`, `coolify.applicationUuid`, `coolify.name`, `coolify.resourceName`, `coolify.projectName`, `coolify.environmentName`, `coolify.pullRequestId`, `coolify.serviceName`, `coolify.version`.
Services: `coolify.type=service`, `coolify.serviceUuid`, `coolify.service.subName`, `coolify.service.subType` (`application` or `database`), `coolify.service.subUuid`.

| | Name |
|---|---|
| app container | `<uuid>-<date>T<time>`, new at every deploy |
| service container | `<service in the text>-<uuid>` |
| database container | `<uuid>` |
| volume of an app | `<uuid>-<name>` (the plan said `_`) |
| volume of a service | `<uuid>_<name>` |
| volume of a database | `postgres-data-<uuid>`, `mariadb-data-<uuid>` |

Apps are on the network `coolify`, a service on its own network. The proxy joins that network. Restart policy: `unless-stopped`.

### C2 — Locked variables: YES

`LAB_LOCKED=canary-locked` is in the container once.

### C3 — Records: YES

```bash
docker exec coolify-db psql -X -At -v ON_ERROR_STOP=1 -U coolify -d coolify -c 'select 1'
```

No password. Writing is refused in a read-only transaction. 748 columns in the 23 tables asked for. Migrations: `535|1`.
Encrypted (`eyJ…`): variables, database passwords, content of file mounts, the basic-auth password. In plain text: Compose text and commands of tasks. `custom_labels` is base64. Each variable is there twice, once with `is_preview`.

Columns the plan needs:

- `projects` (11): canvas_position, created_at, description, icon_path, icon_s3_storage_id, icon_storage_type, id, name, team_id, updated_at, uuid
- `environments` (8): canvas_positions, created_at, description, id, name, project_id, updated_at, uuid
- `applications` (104): base_directory, build_command, build_pack, compose_parsing_version, config_hash, container_present, created_at, custom_docker_run_options, custom_healthcheck_found, custom_labels, custom_network_aliases, custom_nginx_configuration, deleted_at, description, destination_id, destination_type, docker_compose, docker_compose_custom_build_command, docker_compose_custom_start_command, docker_compose_domains, docker_compose_image_overrides, docker_compose_location, docker_compose_raw, docker_registry_image_name, docker_registry_image_tag, dockerfile, dockerfile_location, dockerfile_target_build, domain_dns_statuses, domain_port_overrides, environment_id, fqdn, git_branch, git_commit_sha, git_full_url, git_https_password, git_https_username, git_repository, git_ssh_known_hosts, health_check_command, health_check_enabled, health_check_host, health_check_interval, health_check_method, health_check_path, health_check_port, health_check_response_text, health_check_retries, health_check_return_code, health_check_scheme, health_check_start_period, health_check_timeout, health_check_type, http_basic_auth_argon2id_memory_cost, http_basic_auth_argon2id_time_cost, http_basic_auth_bcrypt_cost, http_basic_auth_hash_algorithm, http_basic_auth_password, http_basic_auth_username, id, install_command, is_http_basic_auth_enabled, is_maintenance_enabled, last_online_at, last_restart_at, last_restart_type, limits_cpu_shares, limits_cpus, limits_cpuset, limits_memory, limits_memory_reservation, limits_memory_swap, limits_memory_swappiness, maintenance_page, manual_webhook_secret_bitbucket, manual_webhook_secret_gitea, manual_webhook_secret_github, manual_webhook_secret_gitlab, max_restart_count, name, noindex_domains, ports_exposes, ports_mappings, post_deployment_command, post_deployment_command_container, pre_deployment_command, pre_deployment_command_container, preview_url_template, private_key_id, publish_directory, redirect, repository_project_id, restart_count, restart_limit_reached, source_id, source_type, start_command, static_image, status, swarm_placement_constraints, swarm_replicas, updated_at, uuid, watch_paths
- `services` (22): compose_parsing_version, config_hash, connect_to_docker_network, created_at, deleted_at, description, destination_id, destination_type, docker_compose, docker_compose_raw, environment_id, id, include_coolify_default_variables, is_container_label_escape_enabled, is_maintenance_enabled, maintenance_page, name, redact_all_env_values_in_logs, server_id, service_type, updated_at, uuid
- `service_applications` (35): created_at, deleted_at, description, domain_dns_statuses, domain_port_overrides, exclude_from_status, exposes, fqdn, human_name, id, image, is_force_https_enabled, is_gzip_enabled, is_include_timestamps, is_log_drain_enabled, is_migrated, is_permanent_redirect_enabled, is_removed_from_compose, is_stripprefix_enabled, last_online_at, last_restart_at, last_restart_type, max_restart_count, name, noindex_domains, ports, redirect, required_fqdn, restart_count, restart_limit_reached, service_id, status, traefik_certificate_resolver, updated_at, uuid
- `service_databases` (25): created_at, custom_type, deleted_at, description, exclude_from_status, exposes, human_name, id, image, is_gzip_enabled, is_include_timestamps, is_log_drain_enabled, is_migrated, is_public, is_removed_from_compose, is_stripprefix_enabled, last_online_at, name, ports, public_port, public_port_timeout, service_id, status, updated_at, uuid
- `environment_variables` (21): comment, created_at, id, is_buildtime, is_literal, is_multiline, is_preview, is_required, is_runtime, is_shared, is_shown_once, key, order, preserve_compose_null, resourceable_id, resourceable_type, updated_at, uses_legacy_escaping, uuid, value, version
- `local_persistent_volumes` (13): container_id, created_at, host_path, id, ignores_compose_driver_options, is_preview_suffix_enabled, mount_path, name, resource_id, resource_type, standalone_sqlite_id, updated_at, uuid
- `local_file_volumes` (17): chmod, chown, content, created_at, fs_path, fs_path_hash, id, is_based_on_git, is_directory, is_host_file, is_preview_suffix_enabled, mount_path, resource_id, resource_type, updated_at, uuid, variable_fs_path
- `scheduled_tasks` (17): application_id, command, consecutive_failures, container, created_at, disabled_reason, enabled, failing_since, frequency, id, name, service_id, team_id, timeout, updated_at, use_shell, uuid
- `standalone_postgresqls` (48): config_hash, created_at, custom_docker_run_options, deleted_at, description, destination_id, destination_type, enable_ssl, environment_id, health_check_enabled, health_check_interval, health_check_retries, health_check_start_period, health_check_timeout, id, image, include_coolify_default_variables, init_scripts, is_include_timestamps, is_log_drain_enabled, is_public, last_online_at, last_restart_at, last_restart_type, limits_cpu_shares, limits_cpus, limits_cpuset, limits_memory, limits_memory_reservation, limits_memory_swap, limits_memory_swappiness, name, ports_mappings, postgres_conf, postgres_db, postgres_host_auth_method, postgres_initdb_args, postgres_password, postgres_user, public_port, public_port_timeout, redact_all_env_values_in_logs, restart_count, ssl_mode, started_at, status, updated_at, uuid
- `standalone_mariadbs` (44): config_hash, created_at, custom_docker_run_options, deleted_at, description, destination_id, destination_type, enable_ssl, environment_id, health_check_enabled, health_check_interval, health_check_retries, health_check_start_period, health_check_timeout, id, image, include_coolify_default_variables, is_log_drain_enabled, is_public, last_online_at, last_restart_at, last_restart_type, limits_cpu_shares, limits_cpus, limits_cpuset, limits_memory, limits_memory_reservation, limits_memory_swap, limits_memory_swappiness, mariadb_conf, mariadb_database, mariadb_password, mariadb_root_password, mariadb_user, name, ports_mappings, public_port, public_port_timeout, redact_all_env_values_in_logs, restart_count, started_at, status, updated_at, uuid

### C4 — Route file: YES

Entry points are `http` and `https`. Folder `/data/coolify/proxy/dynamic`. Door on the gateway of `coolify` (`10.0.1.1:7081`).

| | Result |
|---|---|
| door reached | yes, from `10.0.1.6` |
| by the name `host.docker.internal` | NO. It is `10.0.0.1`, the gateway of another network |
| ufw on | blocked; with a rule for the bridge of `coolify` it works |
| our route active | 2.28 s and 1.91 s |
| certificate, new orders | the same serial, none |
| made-up `X-Forwarded-For` | dropped |
| file removed | old app back in at most 2 s |
| service on its own network | the same |

### C5 — It survives: YES

Same checksum and our answer after: deploy, domain changed and back, "Restart proxy" (2.7 s without an answer, the container is made new), saving the proxy page, reboot.
NOT TESTED: Coolify's own update. No newer version than 4.7.13 was at hand.

### C6 — Who starts the proxy

```bash
docker update --restart=no coolify-proxy; docker stop coolify-proxy
```

With Coolify running: **back after 8 s**, as a new container with `unless-stopped` again. (Source, read only: a job runs every minute, so it can probably take up to a minute.)
With `coolify`, `coolify-db` and `coolify-redis` stopped and policy `no`: still stopped after 2 minutes and a reboot. No timer and no cron line. `coolify-sentinel` keeps running and starts nothing.
Given back in reverse: panel after 3 s, all routes 200.

### C7 — Certificates and outside apps: YES

`acme.json` has the same shape as on Dokploy. The pair fits. With Coolify and proxy stopped, after a reboot, `web` answered 200 on its own address.

### C8 — Copies: YES

MariaDB: 213 entries the same, content too; 500 rows in the copy, `CHECK TABLE` OK. The service's volume: the same.

### D17 on Coolify

The panel's own sign-in is in the records (`is_http_basic_auth_enabled`) and in the container's labels, with a readable hash. An `ipAllowList` on the entry point made `code` answer 403: not in the labels and not in the app's records, only in the proxy's command and in the saved proxy text (`servers.proxy`). A router made by hand in the folder is not in the records. Apps cannot read the proxy's API here (`api.insecure=false`).

### E1 on Coolify

The cleanup runs at midnight. A database that was stopped with Docker stayed, with its image. By the text of the command, apps and services stay as well.
**But "Stop" in the panel removes the containers.** The lab then ran the cleanup with "delete unused volumes" on. That option is off by default. The volume of the stopped service was deleted, with its data.

## Still open

- The takeover half of D19 (rule R2 of plan 0058).
- IPv6 (D18), arm64, cgroup v2, a real firewall, a real reboot, Swarm with VIPs.
- A running Nixpacks app.
- Coolify's update (C5), and an app at 0 on Coolify (E5).
- E3 with ServerDock and a copy beside Dokploy.
