# What a Compose file may hold

<!-- Made from internal/compose/conformance/testdata by `go test ./internal/compose -run Conformance -update`. Do not edit. -->

ServerDock reads an allowlist of the [Compose specification](https://github.com/compose-spec/compose-spec). A file with a key that is refused is not deployed, and the message names the place.

- **works**: it does what the file says.
- **ignored**: accepted, without effect.
- **refused**: with these words.

A key below a refused one is not listed.

| Key | Case | Result | Words |
|---|---|---|---|
| `configs` | refused | refused | configs: configs are not supported: pass values as variables, and secret values as secret variables |
| `include` | refused | refused | include: include: this stack was pasted or uploaded, so it has no project directory: files it names cannot be read (git sources arrive with M5) |
| `jobs` | refused | refused | jobs: not supported by ServerDock |
| `models` | refused | refused | models: not supported by ServerDock |
| `name` | other | refused | name: the file names the stack "blog", but it is being deployed as "shop": remove name or deploy it under that name |
| `name` | same | ignored |  |
| `networks` | default | ignored |  |
| `networks` | other | refused | networks.front: only the default network is supported: the stack's services share one private network |
| `networks.attachable` | refused | refused | networks.default.attachable: network settings are not supported: the stack's services share one private network |
| `networks.driver` | refused | refused | networks.default.driver: network settings are not supported: the stack's services share one private network |
| `networks.driver_opts` | refused | refused | networks.default.driver_opts: network settings are not supported: the stack's services share one private network |
| `networks.enable_ipv4` | refused | refused | networks.default.enable_ipv4: network settings are not supported: the stack's services share one private network |
| `networks.enable_ipv6` | refused | refused | networks.default.enable_ipv6: network settings are not supported: the stack's services share one private network |
| `networks.external` | refused | refused | networks.default.external: external networks are not allowed: the stack's services share their own private network |
| `networks.internal` | refused | refused | networks.default.internal: network settings are not supported: the stack's services share one private network |
| `networks.ipam` | refused | refused | networks.default.ipam: network settings are not supported: the stack's services share one private network |
| `networks.labels` | refused | refused | networks.default.labels: network settings are not supported: the stack's services share one private network |
| `networks.name` | refused | refused | networks.default.name: network settings are not supported: the stack's services share one private network |
| `secrets` | refused | refused | secrets: secrets are not supported: pass values as variables, and secret values as secret variables |
| `services` | ok | works |  |
| `services.annotations` | refused | refused | services.web.annotations: not supported by ServerDock |
| `services.attach` | refused | refused | services.web.attach: not supported by ServerDock |
| `services.blkio_config` | refused | refused | services.web.blkio_config: not supported by ServerDock |
| `services.build` | refused | refused | services.web.build: building images needs a git source, which arrives with M5: use an image |
| `services.cap_add` | refused | refused | services.web.cap_add: extra Linux capabilities are not allowed |
| `services.cap_drop` | refused | refused | services.web.cap_drop: not supported by ServerDock |
| `services.cgroup` | refused | refused | services.web.cgroup: a service cannot choose its cgroup namespace |
| `services.cgroup_parent` | refused | refused | services.web.cgroup_parent: a service cannot choose its cgroup parent |
| `services.command` | list | works |  |
| `services.command` | quotes | refused | services.web.command: a command written as one string cannot use quotes: write it as a list of arguments |
| `services.command` | string | works |  |
| `services.configs` | refused | refused | services.web.configs: configs are not supported: pass values as variables |
| `services.container_name` | refused | refused | services.web.container_name: not supported by ServerDock |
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
| `services.depends_on.condition` | healthy | refused | services.web.depends_on.db.condition: only service_started is supported: services are deployed in order |
| `services.depends_on.condition` | ok | ignored |  |
| `services.depends_on.required` | ok | ignored |  |
| `services.depends_on.restart` | ok | ignored |  |
| `services.deploy` | limits | works |  |
| `services.deploy.endpoint_mode` | refused | refused | services.web.deploy.endpoint_mode: not supported by ServerDock |
| `services.deploy.labels` | refused | refused | services.web.deploy.labels: not supported by ServerDock |
| `services.deploy.mode` | refused | refused | services.web.deploy.mode: not supported by ServerDock |
| `services.deploy.placement` | refused | refused | services.web.deploy.placement: not supported by ServerDock |
| `services.deploy.replicas` | one | ignored |  |
| `services.deploy.replicas` | two | refused | services.web.deploy.replicas: one replica per service in Phase 1 |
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
| `services.entrypoint` | refused | refused | services.web.entrypoint: not supported by ServerDock |
| `services.env_file` | refused | refused | services.web.env_file: env_file: this stack was pasted or uploaded, so it has no project directory: files it names cannot be read (git sources arrive with M5) |
| `services.environment` | list | works |  |
| `services.environment` | mapping | works |  |
| `services.expose` | ok | works |  |
| `services.extends` | refused | refused | services.web.extends: extends: this stack was pasted or uploaded, so it has no project directory: files it names cannot be read (git sources arrive with M5) |
| `services.external_links` | refused | refused | services.web.external_links: a service cannot link to containers outside the stack |
| `services.extra_hosts` | refused | refused | services.web.extra_hosts: not supported by ServerDock |
| `services.gpus` | refused | refused | services.web.gpus: host devices cannot be passed into a container |
| `services.group_add` | refused | refused | services.web.group_add: not supported by ServerDock |
| `services.healthcheck` | refused | refused | services.web.healthcheck: not supported by ServerDock |
| `services.hostname` | refused | refused | services.web.hostname: not supported by ServerDock |
| `services.image` | ok | works |  |
| `services.init` | refused | refused | services.web.init: not supported by ServerDock |
| `services.ipc` | refused | refused | services.web.ipc: a service cannot share the host's or another container's IPC namespace |
| `services.isolation` | refused | refused | services.web.isolation: the isolation technology cannot be chosen from a stack |
| `services.label_file` | refused | refused | services.web.label_file: not supported by ServerDock |
| `services.labels` | refused | refused | services.web.labels: labels are not supported by ServerDock |
| `services.links` | refused | refused | services.web.links: links are not supported: services reach each other by name on the stack's network |
| `services.logging` | refused | refused | services.web.logging: not supported by ServerDock |
| `services.mac_address` | refused | refused | services.web.mac_address: not supported by ServerDock |
| `services.mem_limit` | ok | works |  |
| `services.mem_reservation` | refused | refused | services.web.mem_reservation: not supported by ServerDock |
| `services.mem_swappiness` | refused | refused | services.web.mem_swappiness: not supported by ServerDock |
| `services.memswap_limit` | refused | refused | services.web.memswap_limit: not supported by ServerDock |
| `services.models` | refused | refused | services.web.models: not supported by ServerDock |
| `services.network_mode` | refused | refused | services.web.network_mode: a service cannot use the host's network or join another container's: the stack's services share their own private network |
| `services.networks` | default | ignored |  |
| `services.networks` | other | refused | services.web.networks: only the default network is supported: the stack's services share one private network |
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
| `services.ports` | host-address | refused | services.web.ports[0]: a port cannot be bound to a host address: ServerDock's proxy serves published ports |
| `services.ports` | published | works |  |
| `services.ports` | two | refused | services.web.ports: a service has at most one container port in ServerDock<br>services.web.ports[1]: a service has at most one published port |
| `services.ports` | udp | refused | services.web.ports[0]: only TCP ports are supported |
| `services.ports.app_protocol` | ok | ignored |  |
| `services.ports.host_ip` | refused | refused | services.web.ports[0].host_ip: a port cannot be bound to a host address: ServerDock's proxy serves published ports |
| `services.ports.mode` | host | ignored |  |
| `services.ports.mode` | ingress | ignored |  |
| `services.ports.mode` | other | refused | services.web.ports[0].mode: not supported |
| `services.ports.name` | ok | ignored |  |
| `services.ports.protocol` | tcp | ignored |  |
| `services.ports.protocol` | udp | refused | services.web.ports[0].protocol: only TCP ports are supported |
| `services.ports.published` | ok | works |  |
| `services.ports.target` | ok | works |  |
| `services.post_start` | refused | refused | services.web.post_start: not supported by ServerDock |
| `services.pre_start` | refused | refused | services.web.pre_start: not supported by ServerDock |
| `services.pre_stop` | refused | refused | services.web.pre_stop: not supported by ServerDock |
| `services.privileged` | refused | refused | services.web.privileged: privileged containers can take over the host |
| `services.profiles` | refused | refused | services.web.profiles: not supported by ServerDock |
| `services.provider` | refused | refused | services.web.provider: not supported by ServerDock |
| `services.pull_policy` | refused | refused | services.web.pull_policy: not supported by ServerDock |
| `services.pull_refresh_after` | refused | refused | services.web.pull_refresh_after: not supported by ServerDock |
| `services.read_only` | refused | refused | services.web.read_only: not supported by ServerDock |
| `services.restart` | always | ignored |  |
| `services.restart` | no | refused | services.web.restart: ServerDock restarts every service unless it is stopped: use unless-stopped or always |
| `services.restart` | unless-stopped | ignored |  |
| `services.runtime` | refused | refused | services.web.runtime: the container runtime cannot be chosen from a stack |
| `services.scale` | refused | refused | services.web.scale: not supported by ServerDock |
| `services.secrets` | refused | refused | services.web.secrets: secrets are not supported: pass secret values as secret variables |
| `services.security_opt` | no-new-privileges | works |  |
| `services.security_opt` | unconfined | refused | services.web.security_opt: security options (seccomp, AppArmor, SELinux, unconfined) cannot be changed; only no-new-privileges:true is allowed |
| `services.shm_size` | refused | refused | services.web.shm_size: not supported by ServerDock |
| `services.stdin_open` | refused | refused | services.web.stdin_open: not supported by ServerDock |
| `services.stop_grace_period` | ok | works |  |
| `services.stop_signal` | refused | refused | services.web.stop_signal: not supported by ServerDock |
| `services.storage_opt` | refused | refused | services.web.storage_opt: not supported by ServerDock |
| `services.sysctls` | refused | refused | services.web.sysctls: kernel parameters cannot be set from a stack |
| `services.tmpfs` | refused | refused | services.web.tmpfs: not supported by ServerDock |
| `services.tty` | refused | refused | services.web.tty: not supported by ServerDock |
| `services.ulimits` | refused | refused | services.web.ulimits: not supported by ServerDock |
| `services.umask` | refused | refused | services.web.umask: not supported by ServerDock |
| `services.use_api_socket` | refused | refused | services.web.use_api_socket: not supported by ServerDock |
| `services.user` | refused | refused | services.web.user: not supported by ServerDock |
| `services.userns_mode` | refused | refused | services.web.userns_mode: a service cannot leave the user namespace setting of the daemon |
| `services.uts` | refused | refused | services.web.uts: a service cannot share the host's UTS namespace |
| `services.volumes` | bind | refused | services.web.volumes[0]: bind mounts are not allowed in a stack: a host path can take over the host (use a named volume) |
| `services.volumes` | named | works |  |
| `services.volumes` | socket | refused | services.web.volumes[0]: the Docker socket cannot be mounted: it gives full control of the host |
| `services.volumes.bind` | refused | refused | services.web.volumes[0].bind: bind mounts are not allowed in a stack: a host path or the Docker socket can take over the host |
| `services.volumes.consistency` | refused | refused | services.web.volumes[0].consistency: not supported by ServerDock |
| `services.volumes.image` | refused | refused | services.web.volumes[0].image: not supported by ServerDock |
| `services.volumes.read_only` | ok | works |  |
| `services.volumes.source` | ok | works |  |
| `services.volumes.target` | ok | works |  |
| `services.volumes.tmpfs` | refused | refused | services.web.volumes[0].tmpfs: not supported by ServerDock |
| `services.volumes.type` | tmpfs | refused | services.web.volumes[0]: tmpfs mounts are not supported: use a named volume |
| `services.volumes.type` | volume | ignored |  |
| `services.volumes.volume` | refused | refused | services.web.volumes[0].volume: not supported by ServerDock |
| `services.volumes_from` | refused | refused | services.web.volumes_from: a service cannot mount another container's volumes |
| `services.working_dir` | refused | refused | services.web.working_dir: not supported by ServerDock |
| `version` | ok | ignored |  |
| `volumes` | ok | works |  |
| `volumes.driver` | refused | refused | volumes.data.driver: volume drivers and their options are not allowed (they can mount host paths) |
| `volumes.driver_opts` | refused | refused | volumes.data.driver_opts: volume drivers and their options are not allowed (they can mount host paths) |
| `volumes.external` | refused | refused | volumes.data.external: external volumes are not allowed: a stack may only use volumes ServerDock creates for it |
| `volumes.labels` | refused | refused | volumes.data.labels: not supported by ServerDock |
| `volumes.name` | refused | refused | volumes.data.name: not supported by ServerDock |
| `x-*` | ok | ignored |  |
