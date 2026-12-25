# What a Compose file may hold

<!-- Made from internal/compose/conformance/testdata by `go test ./internal/compose -run Conformance -update`. Do not edit. -->

ServerDock reads an allowlist of the [Compose specification](https://github.com/compose-spec/compose-spec). A file with a key that is refused is not deployed, and the message names the place.

- **works**: it does what the file says; words, where there are some, say how.
- **suggested**: accepted, and a port of it is not opened by itself: a person opens it on the Ports card, or does not.
- **noted**: accepted, without effect; the check says so in these words.
- **refused**: not deployed, with these words.

A key below a refused one is not listed.

| Key | Case | Result | Words |
|---|---|---|---|
| `configs` | refused | refused | configs: configs are not supported: pass values as variables, and secret values as secret variables |
| `include` | refused | refused | include: include: this stack was pasted or uploaded, so it has no project directory: files it names cannot be read (git sources arrive with M5) |
| `jobs` | refused | refused | jobs: not supported by ServerDock |
| `models` | refused | refused | models: not supported by ServerDock |
| `name` | other | refused | name: the file names the stack "blog", but it is being deployed as "shop": remove name or deploy it under that name |
| `name` | same | noted | name: the stack is deployed under this name in any case |
| `networks` | default | noted | networks.default: every stack has one private network of its own |
| `networks` | default-and-own | refused | networks: networks that keep services apart are not supported: every app of this project reaches every other. If every service may reach every other, remove `networks:` from the file |
| `networks` | not-joined | refused | networks: networks that keep services apart are not supported: every app of this project reaches every other. If every service may reach every other, remove `networks:` from the file |
| `networks` | other | refused | networks: networks that keep services apart are not supported: every app of this project reaches every other. If every service may reach every other, remove `networks:` from the file |
| `networks` | own | works | networks.app: every service joins it, so it is the stack's own private network: every app of this project reaches every other |
| `networks` | separate | refused | networks: networks that keep services apart are not supported: every app of this project reaches every other. If every service may reach every other, remove `networks:` from the file |
| `networks` | unused | refused | networks: networks that keep services apart are not supported: every app of this project reaches every other. If every service may reach every other, remove `networks:` from the file |
| `networks.attachable` | refused | refused | networks.default.attachable: network settings are not supported: the stack's services share one private network |
| `networks.driver` | refused | refused | networks.default.driver: network settings are not supported: the stack's services share one private network |
| `networks.driver_opts` | refused | refused | networks.default.driver_opts: network settings are not supported: the stack's services share one private network |
| `networks.enable_ipv4` | refused | refused | networks.default.enable_ipv4: network settings are not supported: the stack's services share one private network |
| `networks.enable_ipv6` | refused | refused | networks.default.enable_ipv6: network settings are not supported: the stack's services share one private network |
| `networks.external` | false | noted | networks.app: every service joins it, so it is the stack's own private network: every app of this project reaches every other<br>networks.app.external: not external is what a network is without it |
| `networks.external` | refused | refused | networks.default.external: external networks are not allowed: the stack's services share their own private network |
| `networks.external.name` | refused | refused | networks.default.external: must be a single value<br>networks.default.external: external networks are not allowed: the stack's services share their own private network |
| `networks.internal` | refused | refused | networks.default.internal: a network without internet access is not supported |
| `networks.ipam` | refused | refused | networks.default.ipam: network settings are not supported: the stack's services share one private network |
| `networks.labels` | refused | refused | networks.default.labels: network settings are not supported: the stack's services share one private network |
| `networks.name` | refused | refused | networks.default.name: network settings are not supported: the stack's services share one private network |
| `secrets` | refused | refused | secrets: secrets are not supported: pass values as variables, and secret values as secret variables |
| `services` | ok | works |  |
| `services.annotations` | refused | refused | services.web.annotations: not supported by ServerDock |
| `services.attach` | refused | refused | services.web.attach: not supported by ServerDock |
| `services.blkio_config` | refused | refused | services.web.blkio_config: not supported by ServerDock |
| `services.build` | refused | refused | services.web.build: building an image is not part of a stack: deploy it from Git as its own service, and name an image here |
| `services.cap_add` | refused | refused | services.web.cap_add: extra Linux capabilities are not allowed |
| `services.cap_drop` | refused | refused | services.web.cap_drop: not supported by ServerDock |
| `services.cgroup` | refused | refused | services.web.cgroup: a service cannot choose its cgroup namespace |
| `services.cgroup_parent` | refused | refused | services.web.cgroup_parent: a service cannot choose its cgroup parent |
| `services.command` | list | works |  |
| `services.command` | quotes | works |  |
| `services.command` | shell | refused | services.web.command: this needs a shell: write the command as a list |
| `services.command` | string | works |  |
| `services.configs` | refused | refused | services.web.configs: configs are not supported: pass values as variables |
| `services.container_name` | ok | noted | services.web.container_name: no effect: ServerDock names containers itself, and services reach each other by the service's name |
| `services.cpu_count` | refused | refused | services.web.cpu_count: not supported by ServerDock |
| `services.cpu_percent` | refused | refused | services.web.cpu_percent: not supported by ServerDock |
| `services.cpu_period` | refused | refused | services.web.cpu_period: not supported by ServerDock |
| `services.cpu_quota` | refused | refused | services.web.cpu_quota: not supported by ServerDock |
| `services.cpu_rt_period` | refused | refused | services.web.cpu_rt_period: not supported by ServerDock |
| `services.cpu_rt_runtime` | refused | refused | services.web.cpu_rt_runtime: not supported by ServerDock |
| `services.cpu_shares` | refused | refused | services.web.cpu_shares: not supported by ServerDock |
| `services.cpus` | ok | works |  |
| `services.cpuset` | refused | refused | services.web.cpuset: not supported by ServerDock |
| `services.credential_spec` | refused | refused | services.web.credential_spec: not supported by ServerDock |
| `services.depends_on` | list | works |  |
| `services.depends_on.condition` | completed | refused | services.web.depends_on.db.condition: a service that runs once and ends is not supported: use the command before a deploy |
| `services.depends_on.condition` | healthy | noted | services.web.depends_on.db.condition: a service is deployed after db's deploy passed its health check |
| `services.depends_on.condition` | ok | noted | services.web.depends_on.db.condition: a service is deployed after db's deploy passed its health check |
| `services.depends_on.required` | ok | noted | services.web.depends_on.db.condition: a service is deployed after db's deploy passed its health check<br>services.web.depends_on.db.required: no effect: only the order of the deploys is followed |
| `services.depends_on.restart` | ok | noted | services.web.depends_on.db.condition: a service is deployed after db's deploy passed its health check<br>services.web.depends_on.db.restart: no effect: only the order of the deploys is followed |
| `services.deploy` | limits | works |  |
| `services.deploy.endpoint_mode` | refused | refused | services.web.deploy.endpoint_mode: not supported by ServerDock |
| `services.deploy.labels` | refused | refused | services.web.deploy.labels: not supported by ServerDock |
| `services.deploy.mode` | refused | refused | services.web.deploy.mode: not supported by ServerDock |
| `services.deploy.placement` | refused | refused | services.web.deploy.placement: not supported by ServerDock |
| `services.deploy.replicas` | one | noted | services.web.deploy.replicas: one copy is what a service has without it |
| `services.deploy.replicas` | two | works |  |
| `services.deploy.replicas` | writable-volume | refused | services.web.deploy.replicas: a service with a writable volume runs one copy: two containers must not write to it |
| `services.deploy.resources` | limits | works |  |
| `services.deploy.resources.limits` | ok | works |  |
| `services.deploy.resources.limits.cpus` | ok | works |  |
| `services.deploy.resources.limits.memory` | ok | works |  |
| `services.deploy.resources.limits.pids` | refused | refused | services.web.deploy.resources.limits.pids: not supported by ServerDock |
| `services.deploy.resources.reservations` | refused | refused | services.web.deploy.resources.reservations: only limits are supported |
| `services.deploy.restart_policy` | refused | refused | services.web.deploy.restart_policy: not supported by ServerDock |
| `services.deploy.rollback_config` | refused | refused | services.web.deploy.rollback_config: not supported by ServerDock |
| `services.deploy.update_config` | refused | refused | services.web.deploy.update_config: not supported by ServerDock |
| `services.develop` | refused | refused | services.web.develop: not supported by ServerDock |
| `services.device_cgroup_rules` | refused | refused | services.web.device_cgroup_rules: device access rules cannot be set from a stack |
| `services.devices` | refused | refused | services.web.devices: host devices cannot be passed into a container |
| `services.dns` | refused | refused | services.web.dns: not supported by ServerDock |
| `services.dns_opt` | refused | refused | services.web.dns_opt: not supported by ServerDock |
| `services.dns_search` | refused | refused | services.web.dns_search: not supported by ServerDock |
| `services.domainname` | refused | refused | services.web.domainname: not supported by ServerDock |
| `services.entrypoint` | empty | refused | services.web.entrypoint: an empty entrypoint is not supported: leave the key out to keep the image's own |
| `services.entrypoint` | list | works |  |
| `services.env_file` | remote | refused | services.web.env_file: env_file https://example.com/.env is a remote reference: ServerDock never fetches Compose files from the network |
| `services.env_file` | works | works |  |
| `services.env_file.format` | raw | refused | services.web.env_file[0].format: not supported: only NAME=value lines are read |
| `services.env_file.path` | long | works |  |
| `services.env_file.required` | optional | works | services.web.env_file: a.env was not pasted: it is optional, so nothing comes from it |
| `services.environment` | empty | noted | services.web.environment: empty: no variables |
| `services.environment` | list | works |  |
| `services.environment` | mapping | works |  |
| `services.expose` | ok | works |  |
| `services.extends` | refused | refused | services.web.extends: extends: this stack was pasted or uploaded, so it has no project directory: files it names cannot be read (git sources arrive with M5) |
| `services.external_links` | refused | refused | services.web.external_links: a service cannot link to containers outside the stack |
| `services.extra_hosts` | refused | refused | services.web.extra_hosts: not supported by ServerDock |
| `services.gpus` | refused | refused | services.web.gpus: host devices cannot be passed into a container |
| `services.group_add` | refused | refused | services.web.group_add: not supported by ServerDock |
| `services.healthcheck` | command | works |  |
| `services.healthcheck` | no-test | noted | services.web.healthcheck: not used: without a test the image's own check stays as it is, and a deploy does not wait for it |
| `services.healthcheck` | none | noted | services.web.healthcheck.test: no effect: a deploy waits for a health check only when the file gives one |
| `services.healthcheck` | shell | works |  |
| `services.healthcheck` | too-slow | noted | services.web.healthcheck: not set, and the deploy does not wait for it: its interval and timeout need 635s, and a deploy waits at most 600s |
| `services.healthcheck.disable` | true | works | services.web.healthcheck.disable: the check is turned off: a deploy does not wait for it |
| `services.healthcheck.interval` | ok | works |  |
| `services.healthcheck.interval` | short | works | services.web.healthcheck.interval: raised to 10s: a check runs no more often |
| `services.healthcheck.retries` | ok | works |  |
| `services.healthcheck.start_interval` | ok | noted | services.web.healthcheck.start_interval: no effect: the check runs at its interval from the start |
| `services.healthcheck.start_period` | ok | works |  |
| `services.healthcheck.test` | ok | works |  |
| `services.healthcheck.test` | unknown-variable | refused | services.web.healthcheck.test: the health check uses $(MISSING), which is not in the service's environment |
| `services.healthcheck.timeout` | ok | works |  |
| `services.hostname` | own-name | noted | services.web.hostname: not set inside the container: other services of the stack reach it by this name already |
| `services.hostname` | refused | refused | services.web.hostname: a hostname other than the service's name is not supported: other services reach it by the service's name |
| `services.image` | ok | works |  |
| `services.init` | ok | works |  |
| `services.ipc` | refused | refused | services.web.ipc: a service cannot share the host's or another container's IPC namespace |
| `services.isolation` | refused | refused | services.web.isolation: the isolation technology cannot be chosen from a stack |
| `services.label_file` | refused | refused | services.web.label_file: not supported by ServerDock |
| `services.labels` | ok | noted | services.web.labels: no effect: ServerDock puts only its own labels on containers |
| `services.labels` | reserved | refused | services.web.labels: serverdock.* labels are reserved: ServerDock sets them itself |
| `services.links` | refused | refused | services.web.links: links are not supported: services reach each other by name on the stack's network |
| `services.logging` | ok | noted | services.web.logging: no effect: ServerDock reads and limits the logs itself |
| `services.logging.driver` | ok | noted | services.web.logging: no effect: ServerDock reads and limits the logs itself |
| `services.logging.options` | ok | noted | services.web.logging: no effect: ServerDock reads and limits the logs itself |
| `services.mac_address` | refused | refused | services.web.mac_address: not supported by ServerDock |
| `services.mem_limit` | ok | works |  |
| `services.mem_reservation` | refused | refused | services.web.mem_reservation: not supported by ServerDock |
| `services.mem_swappiness` | refused | refused | services.web.mem_swappiness: not supported by ServerDock |
| `services.memswap_limit` | refused | refused | services.web.memswap_limit: not supported by ServerDock |
| `services.models` | refused | refused | services.web.models: not supported by ServerDock |
| `services.network_mode` | refused | refused | services.web.network_mode: a service cannot use the host's network or join another container's: the stack's services share their own private network |
| `services.networks` | default | noted | services.web.networks: every stack has one private network of its own |
| `services.networks` | other | refused | services.web.networks: the network front is not declared under the top-level networks |
| `services.networks` | own | works | networks.app: every service joins it, so it is the stack's own private network: every app of this project reaches every other |
| `services.networks.aliases` | refused | refused | services.web.networks.default: network settings (aliases, addresses) are not supported |
| `services.networks.driver_opts` | refused | refused | services.web.networks.default: network settings (aliases, addresses) are not supported |
| `services.networks.gw_priority` | refused | refused | services.web.networks.default: network settings (aliases, addresses) are not supported |
| `services.networks.interface_name` | refused | refused | services.web.networks.default: network settings (aliases, addresses) are not supported |
| `services.networks.ipv4_address` | refused | refused | services.web.networks.default: network settings (aliases, addresses) are not supported |
| `services.networks.ipv6_address` | refused | refused | services.web.networks.default: network settings (aliases, addresses) are not supported |
| `services.networks.link_local_ips` | refused | refused | services.web.networks.default: network settings (aliases, addresses) are not supported |
| `services.networks.mac_address` | refused | refused | services.web.networks.default: network settings (aliases, addresses) are not supported |
| `services.networks.priority` | refused | refused | services.web.networks.default: network settings (aliases, addresses) are not supported |
| `services.networks.use_service_name_alias` | refused | refused | services.web.networks.default: network settings (aliases, addresses) are not supported |
| `services.oom_kill_disable` | refused | refused | services.web.oom_kill_disable: the out-of-memory killer cannot be turned off |
| `services.oom_score_adj` | refused | refused | services.web.oom_score_adj: not supported by ServerDock |
| `services.pid` | refused | refused | services.web.pid: a service cannot share the host's or another container's process namespace |
| `services.pids_limit` | refused | refused | services.web.pids_limit: not supported by ServerDock |
| `services.platform` | refused | refused | services.web.platform: not supported by ServerDock |
| `services.ports` | host-address | suggested | services.web.ports: not opened: TCP 8081 to container port 80: a port bound to one address is not opened by itself |
| `services.ports` | privileged | suggested | services.web.ports: not opened: TCP 22 to container port 22: ports below 1024 cannot be opened for an app; the web address still serves it through a domain |
| `services.ports` | published | works |  |
| `services.ports` | range | refused | services.web.ports[0]: port ranges are not supported |
| `services.ports` | two | suggested | services.web.ports: not opened: TCP 8443 to container port 443: a service has one web port: this one is opened by a person |
| `services.ports` | udp | suggested | services.web.ports: not opened: UDP 53 to container port 53: ports below 1024 cannot be opened for an app |
| `services.ports.app_protocol` | ok | noted | services.web.ports[0].app_protocol: no effect: a label for people |
| `services.ports.host_ip` | ok | suggested | services.web.ports: not opened: TCP 8081 to container port 80: a port bound to one address is not opened by itself |
| `services.ports.mode` | host | noted | services.web.ports[0].mode: no effect: this server has no cluster |
| `services.ports.mode` | ingress | noted | services.web.ports[0].mode: no effect: this server has no cluster |
| `services.ports.mode` | other | refused | services.web.ports[0].mode: not supported |
| `services.ports.name` | ok | noted | services.web.ports[0].name: no effect: a label for people |
| `services.ports.protocol` | sctp | refused | services.web.ports[0].protocol: only TCP and UDP ports are supported |
| `services.ports.protocol` | tcp | noted | services.web.ports[0].protocol: TCP is what a port is without it |
| `services.ports.protocol` | udp | suggested | services.web.ports: not opened: UDP 8053 to container port 53: a UDP port is opened by a person |
| `services.ports.published` | ok | works |  |
| `services.ports.target` | ok | works |  |
| `services.post_start` | refused | refused | services.web.post_start: not supported by ServerDock |
| `services.pre_start` | refused | refused | services.web.pre_start: not supported by ServerDock |
| `services.pre_stop` | refused | refused | services.web.pre_stop: not supported by ServerDock |
| `services.privileged` | refused | refused | services.web.privileged: privileged containers can take over the host |
| `services.profiles` | refused | refused | services.web.profiles: not supported by ServerDock |
| `services.provider` | refused | refused | services.web.provider: not supported by ServerDock |
| `services.pull_policy` | ok | noted | services.web.pull_policy: no effect: every deploy pulls the image it names |
| `services.pull_refresh_after` | refused | refused | services.web.pull_refresh_after: not supported by ServerDock |
| `services.read_only` | refused | refused | services.web.read_only: not supported by ServerDock |
| `services.restart` | always | noted | services.web.restart: ServerDock restarts every service unless it is stopped |
| `services.restart` | no | noted | services.web.restart: ServerDock starts it again when it ends: a one-time task (its command ends) belongs into the command before a deploy or a scheduled job |
| `services.restart` | on-failure | noted | services.web.restart: ServerDock starts it again when it ends, also after a success and with no limit: a one-time task (its command ends) belongs into the command before a deploy or a scheduled job |
| `services.restart` | refused | refused | services.web.restart: not a restart rule: use no, always, on-failure or unless-stopped |
| `services.restart` | unless-stopped | noted | services.web.restart: ServerDock restarts every service unless it is stopped |
| `services.runtime` | refused | refused | services.web.runtime: the container runtime cannot be chosen from a stack |
| `services.scale` | refused | refused | services.web.scale: not supported by ServerDock |
| `services.secrets` | refused | refused | services.web.secrets: secrets are not supported: pass secret values as secret variables |
| `services.security_opt` | no-new-privileges | works |  |
| `services.security_opt` | unconfined | refused | services.web.security_opt: security options (seccomp, AppArmor, SELinux, unconfined) cannot be changed; only no-new-privileges:true is allowed |
| `services.shm_size` | ok | works |  |
| `services.stdin_open` | ok | noted | services.web.stdin_open: no effect: nothing is connected to the program's input, so a program that waits for input may end |
| `services.stop_grace_period` | ok | works |  |
| `services.stop_signal` | refused | refused | services.web.stop_signal: not supported by ServerDock |
| `services.storage_opt` | refused | refused | services.web.storage_opt: not supported by ServerDock |
| `services.sysctls` | refused | refused | services.web.sysctls: kernel parameters cannot be set from a stack |
| `services.tmpfs` | refused | refused | services.web.tmpfs: not supported by ServerDock |
| `services.tty` | ok | noted | services.web.tty: no effect: the program gets no terminal |
| `services.ulimits` | refused | refused | services.web.ulimits: not supported by ServerDock |
| `services.umask` | refused | refused | services.web.umask: not supported by ServerDock |
| `services.use_api_socket` | refused | refused | services.web.use_api_socket: not supported by ServerDock |
| `services.user` | ok | works |  |
| `services.userns_mode` | refused | refused | services.web.userns_mode: a service cannot leave the user namespace setting of the daemon |
| `services.uts` | refused | refused | services.web.uts: a service cannot share the host's UTS namespace |
| `services.volumes` | anonymous | works | services.web.volumes[0]: a volume without a name: it is called web-var-cache-nginx here, and is kept between applies |
| `services.volumes` | bind | refused | services.web.volumes[0]: bind mounts are not allowed in a stack: a host path can take over the host (use a named volume) |
| `services.volumes` | clean-target | works | services.web.volumes[0]: read as /data/sub |
| `services.volumes` | named | works |  |
| `services.volumes` | project-folder | works | services.web.volumes[0]: a folder of the project (data): nothing is read from it. An app with nothing at /data yet gets a new, empty volume, after you say that the folder holds only data |
| `services.volumes` | project-folder-file | refused | services.web.volumes[0]: this looks like a file: take the line out, apply, then add the config file on the service page; if it is a folder, name a volume for it in the file |
| `services.volumes` | project-folder-itself | refused | services.web.volumes[0]: the project folder itself cannot be a volume: it holds the files of the project, and none of them are read |
| `services.volumes` | project-folder-outside | refused | services.web.volumes[0]: the folder is outside the project: nothing is read from this server's disks (name a volume for it) |
| `services.volumes` | project-folder-read-only | refused | services.web.volumes[0]: a read-only folder holds settings or code, which a new volume would not have: put its files in config files on the service page, or build them into the image |
| `services.volumes` | project-folder-shared | refused | services.web.volumes[0]: the folder data, or one inside it, is also mounted in worker at /in: a volume belongs to one mount, so they would not share the data<br>services.worker.volumes[0]: the folder data/in, or one inside it, is also mounted in web at /data: a volume belongs to one mount, so they would not share the data |
| `services.volumes` | selinux | works | services.web.volumes[0]: z is not applied: ServerDock mounts without an SELinux relabel |
| `services.volumes` | socket | refused | services.web.volumes[0]: the Docker socket cannot be mounted: it gives full control of the host |
| `services.volumes.bind` | refused | refused | services.web.volumes[0].bind: bind mounts are not allowed in a stack: a host path or the Docker socket can take over the host |
| `services.volumes.consistency` | refused | refused | services.web.volumes[0].consistency: not supported by ServerDock |
| `services.volumes.image` | refused | refused | services.web.volumes[0].image: not supported by ServerDock |
| `services.volumes.read_only` | ok | works | services.web.volumes[0].type: a named volume is what a mount is without it |
| `services.volumes.source` | ok | works | services.web.volumes[0].type: a named volume is what a mount is without it |
| `services.volumes.target` | ok | works | services.web.volumes[0].type: a named volume is what a mount is without it |
| `services.volumes.tmpfs` | refused | refused | services.web.volumes[0].tmpfs: not supported by ServerDock |
| `services.volumes.type` | tmpfs | refused | services.web.volumes[0]: tmpfs mounts are not supported: use a named volume |
| `services.volumes.type` | volume | noted | services.web.volumes[0].type: a named volume is what a mount is without it |
| `services.volumes.volume` | refused | refused | services.web.volumes[0].volume: not supported by ServerDock |
| `services.volumes_from` | refused | refused | services.web.volumes_from: a service cannot mount another container's volumes |
| `services.working_dir` | ok | works |  |
| `version` | ok | noted | version: obsolete: Docker Compose ignores it too |
| `volumes` | colliding | refused | volumes.db-data: the volumes db_data and db-data would both be called db-data: rename one |
| `volumes` | ok | works |  |
| `volumes` | underscore | works | volumes.db_Data: the volume is called db-data here: names have lowercase letters, digits and - |
| `volumes.driver` | local | noted | volumes.data.driver: a volume is local without it |
| `volumes.driver` | refused | refused | volumes.data.driver: volume drivers and their options are not allowed (they can mount host paths) |
| `volumes.driver_opts` | refused | refused | volumes.data.driver_opts: volume drivers and their options are not allowed (they can mount host paths) |
| `volumes.external` | false | noted | volumes.data.external: not external is what a volume is without it |
| `volumes.external` | refused | refused | volumes.data.external: external volumes are not allowed: a stack may only use volumes ServerDock creates for it |
| `volumes.external.name` | refused | refused | volumes.data.external: must be a single value<br>volumes.data.external: external volumes are not allowed: a stack may only use volumes ServerDock creates for it |
| `volumes.labels` | refused | refused | volumes.data.labels: not supported by ServerDock |
| `volumes.name` | refused | refused | volumes.data.name: not supported by ServerDock |
| `x-*` | ok | noted | x-common: an extension field: it only holds values for anchors |
