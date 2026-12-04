# Spike results

Measured in the VM lab (`lab/lab.sh`, merged in #340). Each result says what it changes in the plans.
S0 and S15 are from a `lab-mini` guest (1 vCPU, 2 GiB); S5b to S13, S5d, S6b and S16 from a `lab-mid` guest (2 vCPU, 4 GiB, S6b with a 2 GiB swapfile); both Ubuntu 24.04 cloud image.

## S0: what does k3s cost at idle? (2026-11-16)

Stock k3s v1.37.2 (stable channel), SQLite datastore, defaults, no Bothy workloads, 3 minutes to settle.

| | MiB used |
|---|---|
| OS before k3s | 319 |
| After k3s settled | 975 |
| **k3s tax** | **about 656** |
| k3s server process RSS | 694 |
| Left available on a 2 GiB guest | 992 |

Stock pods are small (Traefik 18, metrics-server 16, CoreDNS 10, local-path 6, svclb 0 MiB).
The cost is the k3s server itself. Disabling `metrics-server` and `servicelb` saved about 27 MiB
(tax about 630, server RSS 698): **trimming does not change the order of magnitude.**

**What it changes:** the plans gave Bothy's own pieces about 170 MiB. On k3s a mini install is about
0.8 GiB (k3s tax + core, core not yet measured), against about 0.17 GiB for the same core under Compose.
So k3s is not "thin" in absolute terms; it buys self-healing, atomic upgrades and resource
policy at roughly 0.65 GiB.

**Decision (by the goal of #315, that many people can install it):**
- **k3s-first applies to hosts with at least 4 GiB RAM** (an OCI A1 or any ordinary VM). The tax is under 20% of
  the box and the guarantees are worth it.
- **Hosts under 4 GiB get the Compose install**, a supported path, not a failure mode. The hybrid design
  already keeps Compose, so this costs no new work except documenting the floor in the installer preflight.
- The installer's preflight refuses k3s below the floor and offers Compose.

Open: the floor of 4 GiB is a judgement from this one number; confirm with `lab-std` once core exists.

## S15: can the lab guest reach the host? (2026-11-16)

QEMU user networking shows the host's loopback to the guest as `10.0.2.2`. cloud-init drops NEW
connections to it at each boot.

| State | Guest to host port 8080 |
|---|---|
| rule in place | blocked |
| rule removed by guest root | **reachable** (HTTP 302) |

**What it changes:** the lab is for our own installer and k3s tests, never for untrusted code. Real
isolation (`restrict=on` plus one allowed proxy) is future work; see `lab/README.md`.

## Coexistence spikes S5b, S5c, S6, S9 to S13 (2026-11-16)

Setup: `lab/lab.sh up lab-mid` (2 vCPU, 4 GiB, no swap), Ubuntu 24.04 guest kernel 6.8.0-147-generic,
Docker 29.1.3 (`docker.io`, firewall backend `iptables`, which is iptables-nft 1.8.10), k3s v1.37.2+k3s1
from `curl -sfL https://get.k3s.io | sh` run inside the guest (defaults: flannel vxlan, Traefik, servicelb,
kube-router network policy). Probes were plain busybox `httpd` containers and pods; scripts were fed to
`lab.sh ssh lab-mid 'bash -s'`. **The VM's Ubuntu kernel is not the WSL kernel**: every guest result
below is about Docker + k3s userland behaviour, not about WSL kernel support (see S12/S13).
Side finding: the lab's slirp resolver (10.0.2.3) returns NXDOMAIN for `example.com`; probes used
`archive.ubuntu.com`. Unrelated to the spikes.

### S5b: Docker port vs. k3s hostPort on the same port. Result: PASS (with a sharper rule than the plan)

The plan said "bind() never fails, second DNAT rule, first wins". Measured: **bind() never fails, in either
order, and which DNAT wins depends on the packet path and on which daemon touched the chain last.**

```
docker run -d --name d1 -p 9090:80 busybox httpd...       # docker-proxy listens 0.0.0.0:9090
kubectl apply -f p1.yaml   # hostPort 9090  -> Running, no error, no event
ss -ltnH diff before/after the pod:  identical (portmap/CNI hostPort opens NO listener)
iptables-save -t nat diff:  + CNI-DN-<hash> chain (DNAT --to 10.42.0.10:80) + 1 jump from CNI-HOSTPORT-DNAT
nft list ruleset:           same additions, in the iptables-nft "ip nat" table
```

Chain order was `PREROUTING: KUBE-SERVICES, DOCKER, CNI-HOSTPORT-DNAT` (same in OUTPUT). Winner by path
(body returned by the service):

| Path to :9090 | Winner |
|---|---|
| `curl localhost` / node IP on the host (OUTPUT) | DOCKER |
| a pod to the node IP | DOCKER |
| a container on `docker0` to the node IP or 172.17.0.1 (PREROUTING; the DOCKER rule has `! -i docker0`) | **POD** |
| container stopped (docker-proxy and DNAT gone) | POD, for everyone |

Reverse order (pod on 9091 first, then `docker run -p 9091:80`): `docker run` exits 0, docker-proxy binds, Docker wins
from the host and the pod wins from `docker0`. **After `systemctl restart docker` the order flipped to
`CNI-HOSTPORT-DNAT, DOCKER`** (Docker re-inserted its jump after k3s's) and the pod then won everywhere. So the
winner is not stable across restarts. A plain host process (python on 9092) plus a pod hostPort 9092: the pod is
created and silently shadows the host listener (curl returned the pod). A genuine `bind()` failure happens only
Docker-vs-host-process (`failed to bind host port 0.0.0.0:9092/tcp: address already in use`), never involving hostPort.

**What it changes:** the preflight must check three things, not one: `ss -ltnH` (host listeners and docker-proxy),
the published ports of running containers (`docker ps --format '{{.Ports}}'`), and every `--dport` in
`iptables-save -t nat` (`CNI-DN-*`, `DOCKER`). Rule for Bothy: **Bothy's k3s modules never use `hostPort`** (use the
Traefik service on a port preflight has proven free) and every Docker-module port is allocated from the same registry
as k3s service ports. The "before/after diff of `iptables-save -t nat` for the live containers" stays a valid
acceptance gate. Not run: the 32 live containers (this is a lab).

### S5c: restarts and kubeconfig. Result: PASS; two items INCONCLUSIVE (`wsl --shutdown`, minikube)

Containers had `--restart unless-stopped`; probe: `wget` of an `archive.ubuntu.com` URL from a pod and from a container.

| Action | Containers | Pods | Egress |
|---|---|---|---|
| `systemctl restart docker` with k3s up | recovered (`Up 8 seconds`, new StartedAt) | untouched: restart counts and pod IPs identical | pod OK, container OK |
| `systemctl restart k3s` with Docker up | untouched (same StartedAt) | all Running again in about 40 s, same IPs (metrics-server slower to be Ready) | pod OK, container OK, a **new** pod OK |
| container **without** a restart policy, Docker restarted | stays `Exited` (live-restore is off) | n/a | n/a |

Kubeconfig: a canary `~/.kube/config` (sha256 and mtime) was created first; after both restarts and a **re-run of the
get.k3s.io installer** hash and mtime were unchanged. k3s wrote only `/etc/rancher/k3s/k3s.yaml` (root, 0600);
`sudo k3s kubectl` creates `/root/.kube/cache` (discovery cache), never `config`.

Not tested: `wsl --shutdown` (forbidden) and minikube (not in the VM; its docker-driver bridge, and the claim that
10.42/16 and 10.43/16 do not overlap it, remain reasoning only).

**What it changes:** every Bothy Docker module needs `restart: unless-stopped` (or `always`), otherwise a Docker restart
drops it while the k3s core keeps running. The installer never writes `~/.kube`; a user kubeconfig entry, if wanted,
is a separate explicit command (`k3s kubectl config view --raw`).

### S6: Docker module over its limit, core unaffected. Result: PASS for a limited container; **hazard for an unlimited one**

`docker run --memory 64m --memory-swap 64m` allocating 200 MB inside (pid 1 kept alive so the cgroup can be read):

```
docker-<id>.scope/memory.max     67108864
docker-<id>.scope/memory.events  max 18  oom 1  oom_kill 1  oom_group_kill 0
system.slice/k3s.service, kubepods.slice, docker.service, containerd.service  memory.events: all zero, before and after
sum of oom_kill over every cgroup under kubepods.slice: 0; pod restart counts unchanged; k3s and docker active
kernel: Memory cgroup out of memory: Killed process (sh) ... oom_memcg=/system.slice/docker-<id>.scope
```

A container that hits its own cgroup limit is the only thing killed (`docker inspect`: `OOMKilled=true`).

`oom_score_adj` (measured): `k3s-server -999`, `dockerd -500`, Docker's containerd -999, k3s containerd-shim 1,
Docker containers 0. **k3s pods get adj by QoS class: BestEffort 1000, Burstable 983**; in this install Traefik, svclb,
CoreDNS, local-path and the test pods were BestEffort or Burstable. Kernel ranking (`/proc/*/oom_score`) with an
unlimited Docker container holding 1.8 GiB at adj 0:

```
score=1349 adj=1000 rss=96MiB   traefik          <- ranked first
score=1333 adj=1000 (httpd pods)   score=1331 adj=983 coredns
score= 736 adj=0    rss=409MiB (the Docker sh)   score=734 adj=100 systemd
```

adj 1000 adds a whole memory's worth of score, so **under a global OOM every BestEffort pod outranks any Docker
container, whatever its size** (ranking only: no kill observed). With `--oom-score-adj=1000` the hog ranked first (1415), so
adjusting does matter. A real global OOM (unlimited container allocating 5 GB on the 4 GiB, swapless guest) was run
once: **the guest wedged for more than 8 minutes** (ssh banner timeouts, qemu at 100% CPU), the last journal line was
`k3s-server invoked oom-killer` and journald stopped logging, so the victim was **not observed** and the VM was
powered off. INCONCLUSIVE on who dies; a measured hazard on "the host stays usable". Part of the stall may be the lab's
serial console; not isolated. A Guaranteed pod's adj was not measured (documented value -997).

**What it changes:** (1) every Docker module **must** carry a memory limit and a positive `oom_score_adj`
(suggest 500 to 1000); with a limit the case passes. (2) Bothy's k3s core pods must be **Guaranteed** (requests equal
limits); the stock add-ons are not. (3) Preflight refuses hosts with no swap and under 4 GiB, and the budget gate
counts Docker module limits so a global OOM is never reached. (4) Re-measure the victim on a host with swap before
the go/no-go is final.

### S9: `k3s-killall.sh` and `k3s-uninstall.sh` leave Docker alone. Result: PASS

Containers `pub9` (published 9393), `nets`, `dc`, plus a user network; `iptables-save` normalised (counters zeroed),
`nft list ruleset`, links.

| | iptables lines | Docker lines (DOCKER, docker0, 172.17, br-) | k3s lines (KUBE, CNI, FLANNEL, 10.42/43) |
|---|---|---|---|
| before | 366 | 29 | 314 |
| after `k3s-killall.sh` | 52 | 29 (**identical**) | 0 |
| after `k3s-uninstall.sh` | 52 | 29 (**identical**) | 0 |

The diff is 314 removed lines and 0 added. Containers kept StartedAt, pid and restart count; the published port
answered; container egress and a new container with a new published port worked after both scripts; a Docker restart
afterwards was fine. `cni0`, `flannel.1` and the pod veths were removed, `docker0` untouched; `ip_forward` stays 1.
Not tested: killall's `iptables-save | iptables-restore` flush racing a concurrent Docker network create.

**What it changes:** "remove k3s" is a rollback that does not endanger Docker modules; the uninstall path may call the stock scripts.

### S10: Docker restart and pod egress; firewall backend. Result: PASS, with a pin

Pod and container egress were OK after `systemctl restart docker` (S5c). `docker info`: `Firewall Backend: iptables`
(Docker 29.1.3, Ubuntu 24.04). `iptables -S FORWARD`: `-P FORWARD DROP` when Docker enabled forwarding first,
`-P FORWARD ACCEPT` after a reboot where `ip_forward` was already 1 (Docker only sets DROP when it turns forwarding on),
so **do not rely on the policy**. After a Docker restart the FORWARD order was `DOCKER-USER, DOCKER-FORWARD,
KUBE-ROUTER-FORWARD, ...`; k3s traffic was unaffected.

The other backend (`/etc/docker/daemon.json` `{"firewall-backend":"nftables"}`):
- switched **in place** (`systemctl restart docker`) on a host where the iptables backend had run: **container egress
  FAILED** (`-P FORWARD DROP` left in `ip filter`, Docker's nft table does not accept through it), pod egress OK;
- after a **reboot** with the nftables backend from the start: container egress, pod egress and a published port
  (also reached from a pod) all OK, FORWARD policy ACCEPT. Docker's rules then live in `table ip docker-bridges`, not in `iptables-save`.

**What it changes:** the preflight records `docker info` `Firewall Backend` and `iptables --version` (nf_tables vs
legacy). Both backends coexist with k3s on a fresh boot, but **never switch backend on a live host without a reboot**.
The S5b check must read both views: `iptables-save -t nat` and `nft list ruleset` (Docker's DNAT is invisible to
iptables-save under the nftables backend). Legacy (non-nft) iptables was not tested.

### S11: mount propagation. Result: PASS (failure reproduced; fix verified)

Guest `/` was `shared` (systemd). There, a hostPath pod with `mountPropagation: HostToContainer` and a privileged
`Bidirectional` pod both ran, a host submount showed inside the first, and `docker -v ...:rslave` / `:rshared` worked.
After `mount --make-rprivate /` (the WSL box reads `private` from `findmnt -o TARGET,PROPAGATION /`; ext4 on `/dev/sdd`):

```
HostToContainer: CreateContainerError: path "/srv/hp" is mounted on "/" but it is not a shared or slave mount
Bidirectional:   CreateContainerError: path "/srv/hp" is mounted on "/" but it is not a shared mount
docker -v /srv/hp:/hp:rslave -> Error response from daemon: ... is mounted on / but it is not a shared or slave mount
docker -v /srv/hp:/hp        -> works (default propagation)
```

Core k3s pods (no propagation mounts) kept running; plain hostPath is fine. After `mount --make-rshared /` both pods
and `:rshared` worked again. Not tested: persistence across a WSL restart.

**What it changes:** the preflight reads `findmnt -no PROPAGATION /`; if `private`, the installer installs a oneshot
unit running `mount --make-rshared /` ordered `Before=k3s.service docker.service`, and Bothy modules avoid
`rslave`/`rshared` mounts unless that unit is present.

### S12: kernel support for the network-policy controller. Result: PASS in the guest; WSL host PASS by config only

Guest (Ubuntu kernel, **not evidence about WSL**): `ip_set`, `xt_set`, `nft_compat`, `nf_tables`, `xt_comment`, `xt_mark`,
`overlay`, `vxlan` present; the kube-router controller (v2.11.1-k3s1) started on its iptables path, created ipsets
(`KUBE-DST-*`) and `KUBE-NWPLCY-*` chains, and a `deny-all` ingress NetworkPolicy turned a working pod-to-pod `wget`
into `Connection refused`. No system `ipset` binary was needed.

Host, read-only (`/proc/config.gz`, `/proc/modules`; kernel 6.18.58.1-microsoft-standard-WSL2):

```
CONFIG_IP_SET=m  IP_SET_HASH_IP/NET/IPPORT/IPPORTIP/IPPORTNET/NETPORTNET/NETNET/NETPORT/NETIFACE=m  IP_SET_LIST_SET=m
CONFIG_NETFILTER_XT_SET=m  XT_MATCH_COMMENT/MARK/MULTIPORT/CONNTRACK/ADDRTYPE/PHYSDEV/IPVS=m  XT_TARGET_MASQUERADE/MARK/REDIRECT/CT=m
CONFIG_NF_TABLES=y NFT_COMPAT=m NFT_NAT=y NFT_MASQ=y NF_NAT=y NF_CONNTRACK=y
CONFIG_VXLAN=y VETH=y BRIDGE=m BRIDGE_NETFILTER=m OVERLAY_FS=y CGROUP_BPF=y MEMCG=y CFS_BANDWIDTH=y PSI=y
/proc/modules already lists: ip_set xt_set xt_comment xt_mark xt_multiport xt_conntrack xt_addrtype xt_MASQUERADE nft_compat br_netfilter bridge
/sys/fs/cgroup is cgroup2fs, controllers: cpuset cpu io memory hugetlb pids rdma
```

**What it changes:** the WSL kernel provides everything the controller needs (modules the box already loads), but this is
**not proven by a run** until k3s starts on WSL itself. Preflight: `grep -E 'ip_set|xt_set' /proc/modules` or
`modprobe -n ip_set`, and `cat /sys/fs/cgroup/cgroup.controllers` containing `memory cpu pids`.

### S13: filesystem under the k3s data dir. Result: PASS by read-only check on the host; not exercised

`findmnt -T "$HOME"`: `/` on `/dev/sdd`, **ext4** (`rw,relatime,discard,errors=remount-ro`), not `/mnt/c`. The kernel
supports `9p` and `virtiofs`, so a user could place data on one. **What it changes:** preflight
`findmnt -no FSTYPE -T /var/lib/rancher/k3s` (nearest existing parent) must be `ext4`, `xfs` or `btrfs`; refuse `9p`,
`drvfs`, `fuseblk`, `virtiofs`, `nfs`. No fsync latency benchmark was run.

### Go/no-go delta for k3s

Nothing here blocks k3s and Docker on one host. Hard requirements that came out: Docker modules carry memory limits,
`oom_score_adj` and `restart: unless-stopped`; Bothy's k3s core is Guaranteed QoS and uses no `hostPort`; preflight
checks listeners plus both firewall views plus `/` propagation, and refuses swapless hosts under 4 GiB. Open: who dies
on a real global OOM (the lab wedged), `wsl --shutdown` recovery, minikube, and S7, S8, S14 (Tailscale, not run).

## Edge, OOM and admission spikes S5d, S6b, S16 (2026-11-16)

Setup: `lab-mid` again (2 vCPU, 4 GiB, Ubuntu 24.04 guest, kernel 6.8.0-147-generic), a fresh disk per spike (`lab.sh reset`; S5d and S16 shared one guest),
Docker 29.1.3 (`docker.io`, iptables backend), **k3s v1.37.2+k3s1 (Kubernetes v1.37.2+k3s1)**, containerd 2.3.7-k3s1,
Traefik chart 41.6.101 (image 3.7.15), klipper-lb v0.4.17. Guest only; nothing on the live box was touched; no Tailscale. Probes were
busybox `httpd` pods and containers. An "external client" was a separate network namespace behind a veth, routed through the
node, so its packets enter `PREROUTING` on a non-Docker interface (the closest a single VM gets to a tailnet or LAN client).
Node IP in the guest: 10.0.2.15.

### S5d: does ServiceLB use hostPort? Result: PASS (answered: yes, hostPort). The default is **not** safe next to Docker

**What ServiceLB is.** A `type: LoadBalancer` Service on port 8081 produced a DaemonSet `svclb-weblb-<hash>` in `kube-system`
(and `svclb-traefik-<hash>` for the stock Traefik service). Its pod spec (`kubectl get ds -o yaml`, pod `hostNetwork` unset):

```
image: rancher/klipper-lb:v0.4.17      env SRC_PORT=8081 DEST_PORT=8081 DEST_IPS=<service ClusterIP>
ports: - containerPort: 8081  hostPort: 8081  name: lb-tcp-8081  protocol: TCP
securityContext: capabilities add NET_ADMIN        pod securityContext sysctl net.ipv4.ip_forward=1
priorityClassName: system-node-critical            qosClass BestEffort      hostNetwork: <unset>
svclb-traefik: lb-tcp-80 hostPort 80, lb-tcp-443 hostPort 443
```

So it is **hostPort** (the CNI portmap path of S5b), not hostNetwork, and on top of it kube-proxy writes the LoadBalancer-IP
rule (`kubectl get svc`: EXTERNAL-IP 10.0.2.15, the node IP). Views, with the Service on 8081:

```
ss -ltnp            no listener on 8081, 80 or 443 (portmap opens none; kube-proxy opens none)
iptables-save nat   CNI-HOSTPORT-DNAT -p tcp --dports 8081 -> CNI-DN-<h> ... DNAT --to-destination 10.42.0.11:8081
                    KUBE-SERVICES -d 10.0.2.15/32 --dport 8081 "default/weblb loadbalancer IP" -j KUBE-EXT-<h>   (first in PREROUTING and OUTPUT)
nft list ruleset    the same rules in the iptables-nft "ip nat" table (CNI-DN-*, KUBE-SERVICES ... ip daddr 10.0.2.15 tcp dport 8081)
```

**Collision with a Docker container publishing the same port** (`docker run -p 8081:80`; `docker run` exit 0, docker-proxy
binds `0.0.0.0:8081` and `[::]:8081`, the Service keeps working, no event, no error on either side):

| Path to node-IP:8081 | Winner | Why |
|---|---|---|
| `curl localhost` on the host | **DOCKER** | no DNAT for 127.0.0.1: docker-proxy's listener answers |
| `curl 10.0.2.15` on the host | **POD** (svclb) | `KUBE-SERVICES` LB-IP rule is first in OUTPUT, before `DOCKER` |
| a pod to the node IP | **POD** | same |
| a container on docker0 to the node IP or 172.17.0.1 | **POD** | same (and the DOCKER rule has `! -i docker0`) |
| external client (netns on a veth) | **POD** | PREROUTING: `KUBE-SERVICES` first. Counters after 7 requests: `DOCKER ... DNAT` 0 packets, `CNI-DN` 7, `KUBE-SERVICES` LB rule 4 |

Differences from S5b (a bare hostPort pod): there Docker won the host path and the pod lost only from docker0; with ServiceLB
**the pod wins every path to the node IP, so a Docker module is reachable only on localhost.** `systemctl restart docker`
re-inserted `DOCKER` after `CNI-HOSTPORT-DNAT` (PREROUTING order `KUBE-SERVICES, CNI-HOSTPORT-DNAT, DOCKER`) and changed nothing,
because the `KUBE-SERVICES` jump comes first either way. Reverse order (Docker on 8082 first, then the LoadBalancer Service):
same table, the svclb pod became Running without complaint. Stopping the container hands everything to the pod.
Stock install, nothing deployed by us: **Docker on host port 80** (`docker run -p 80:80`) exits 0, localhost answers from Docker,
the external client gets Traefik's `404 page not found`. On this box a stock `get.k3s.io` install would therefore take over
node-IP ports 80 and 443 for tailnet clients away from the Docker Traefik and portal, silently (inferred from the Docker-on-80 test; the live box was not touched).

**Alternatives** (servicelb disabled with `/etc/rancher/k3s/config.yaml` `disable: [servicelb]`; the svclb DaemonSets disappeared
after the k3s restart):

(b) **Traefik as NodePort 30080/30443** (`HelmChartConfig` `ports.web.nodePort`). Quirk, not root-caused: the Helm upgrade
(revision 2) applied the node ports but the live Service stayed `type: LoadBalancer` with a stale `status.loadBalancer.ingress` of
10.0.2.15, so kube-proxy kept the LB-IP rules and :80 still answered; after `kubectl patch svc -p '{"spec":{"type":"NodePort"}}'` :80
was refused, as it should be. Then: `ss` shows **no listener** on 30080 (kube-proxy holds nothing). `docker run -p 30080:80`
succeeds (exit 0, docker-proxy binds). Winners: localhost -> Docker; node IP, external client, docker0 -> **Traefik**
(`KUBE-NODEPORTS` hangs off `KUBE-SERVICES`, which is first); unchanged after `systemctl restart docker`; reverse order (Docker
on 30081, then a NodePort Service pinned to 30081) identical. Outside the range there is no collision: with the Service on a
NodePort, `docker run -p 80:80` was reachable from every path including the external client. So NodePort is a **silent shadow
inside 30000-32767 and clean outside it**; the range is below the ephemeral range 32768-60999 here. It cannot publish :80 or :443
unless the apiserver `--service-node-port-range` is widened, which brings the shadowing to those ports.

(a) **Traefik as a hostNetwork pod** (`HelmChartConfig`: `hostNetwork: true`, `service.enabled: false`, `ports.web.port: 80`,
`ports.websecure.port: 443`, `runAsUser: 0` with `NET_BIND_SERVICE` added; nothing was tried with a non-root user). `ss -ltnp`:
`traefik` on `*:80 *:443 *:9100 *:8080`, a **real listener**; `iptables-save -t nat` has no `CNI-DN` and no rule for 80/443.
- `docker run -p 80:80` while Traefik holds 80: **fails**, exit 125, `driver failed programming external connectivity ... failed to bind
  host port ... address already in use` (the container is left in state Created).
- Reverse (Docker has 80, then Traefik starts): Traefik `CrashLoopBackOff`, log
  `listen tcp :80: bind: address already in use`; it came up on its own within about 2 minutes of the port being released
  (back-off). The external client got the Docker body in the meantime.
- Side findings. (1) hostNetwork also opens Traefik's `8080` (`/ping` 200) and `9100` (`/metrics` 200) on every interface;
  both answered the external client. (2) With the chart's default `RollingUpdate` (`maxSurge 1, maxUnavailable 0`) a rollout
  **deadlocks**: the new pod stays `Pending` (the scheduler sees host-port 80/443 taken by the old pod) and the old one is
  never terminated; with `maxSurge: 0, maxUnavailable: 1` the rollout finished in seconds.
- **Admission needed:** hostNetwork, root and an added capability violate Pod Security `baseline` and `restricted`
  (S16: `host namespaces (hostNetwork=true)`). The edge namespace must be exempt (`kube-system` in the admission config of S16, or
  a namespace labelled `pod-security.kubernetes.io/enforce=privileged`); on stock k3s (default level `privileged`) it needs nothing.

**Verdict.** Default ServiceLB: **unsafe** next to Docker modules (hostPort plus an LB-IP rule that beats `DOCKER`, silent, and it
claims 80/443 on install). NodePort: safe only if 30000-32767 is reserved in the same port registry as Docker modules (a Docker
port inside it is silently dead from the network), and it cannot serve :80/:443 without widening that range. **hostNetwork
Traefik with `--disable servicelb` is the only option where a collision is a loud failure on both sides**, and it is visible to the
S5b preflight (`ss -ltnp`). **Recommendation: `disable: [servicelb]` at install, Traefik hostNetwork in an exempt edge
namespace on ports the registry hands out, `maxSurge: 0`, admin and metrics entrypoints bound to loopback or disabled (the
last two are advice, not tested).** NodePort is the fallback where hostNetwork is unwanted, with the range reserved. What it
changes: `architecture.md` s5 (ASSUMPTION K) is confirmed as a risk; the installer writes the `config.yaml` above before
the first k3s start. Not tested: UDP, IPv6 (QEMU user networking has it off), a second node, Tailscale.

### S6b: global OOM on a guest with swap. Result: PASS (victims measured, guest survived); the S6 wedge was not reproduced and its cause is not isolated

Guest: `lab-mid`, 4 GiB, **2 GiB swapfile** (`fallocate`, `mkswap`, `swapon /swapfile`, priority -2), `vm.swappiness = 60` (the
Ubuntu default, unchanged), `vm.overcommit_memory = 1`. The swapfile is a file on the guest's qcow2 disk: it adds no host RAM, the
VM scope `lab.sh` creates keeps `MemoryMax 4992M`, `MemorySwapMax=0` and `CPUQuota 200%`, so a thrash costs host disk I/O
(run 1 wrote 533 175 pages, about 2.0 GiB, to swap) and at most two host cores, and cannot take the host's memory. Two changes
against S6, both to read the result: swap, and the guest's **console log level cut** (`kernel.printk = 3 4 1 3`, so the OOM
report is not written to the serial file) with a persistent journal. Stock k3s pods present (CoreDNS, Traefik, svclb, metrics-server,
local-path) plus one Guaranteed test pod.

Hog: `docker run -d --oom-score-adj <A> python:3.12-alpine` appending 64 MiB `bytearray`s every 0.1 s up to 9.4 GiB (150 steps), no `--memory`
limit (so unlimited, not the S6 `sh` allocator). Driver on the host: `lab.sh ssh` probe every 4 s, hard cap 240 s, `lab.sh down`
if ssh was dead for more than 180 s. **The watchdog never fired** (longest ssh silence about 40 s).

| Run | A | Killed by the kernel (in order) | Core daemons and Guaranteed pod | ssh from the host | Pods back |
|---|---|---|---|---|---|
| 1 | 0 | `traefik` (adj 1000, anon 17.8 MB), `coredns` (adj 983, 11.8 MB), then the hog (adj 0, 3.6 GB), at +81 s | k3s-server, dockerd, containerd, sshd, `guar`: **alive**, 0 restarts | silent between +43 s and +83 s, load 20 | Traefik and CoreDNS `restartCount 1` (`OOMKilled`, exit 137), Ready 47 s after the kill; metrics-server restarted once (exit 0, probe-driven) |
| 2 (repeat) | 0 | `coredns` (adj 983), then the hog (3.2 GB), at +62 s | same | silent about 34 s (+4 s to +38 s) | Traefik and metrics-server restarted by probe failures (not in the OOM list); CoreDNS killed |
| 3 | 500 | the hog only (adj 500, 3.5 GB), at +36 s | same; `oom_kill` under `kubepods.slice` unchanged | **never lost**, one slow probe of 11 s | Traefik, CoreDNS, metrics-server flapped Unready on probe timeouts, no restart |

Per-cgroup `memory.events` after run 1 (all zero before): `kubepods.slice oom_kill 4 oom_group_kill 2` (besteffort 2/1,
burstable 2/1), `system.slice oom_kill 1` (the hog's docker scope); `system.slice/k3s.service`, `docker.service`,
`containerd.service`, `ssh.service` all `oom_kill 0`. After run 3 `kubepods.slice` was still 4/2: only `system.slice` grew. All
three are global OOMs (`global_oom`, `CONSTRAINT_NONE`), `docker inspect` of the hog: `OOMKilled=true`, exit 137.
The kernel scores a task as (RSS + swapped pages) * 1000 / (RAM + swap pages) + adj. With 5.9 GiB of RAM plus swap, a 3.3 GiB hog scores
about 560 at adj 0 (my arithmetic, not read from `oom_score`) against about 1000 for a BestEffort Traefik, and about 1060 at adj 500:
**an unlimited Docker container at adj 0 is not the first victim; the stock Traefik and CoreDNS are collateral, and at adj 500 the hog
wins by a narrow margin.** Run 1 and 2 differ in who else died, so the ordering among the stock pods is
not deterministic; the finding is the set (Traefik, CoreDNS) not the order.

One unplanned run (n=1): a mistaken `swapon -a` left the guest **without** swap (it only enables fstab entries) for the start of
run 3's first attempt. A hog at adj 500 was killed after 9 s, only it, and the guest never stopped answering ssh. So the S6
wedge (more than 8 minutes, qemu at 100% CPU) did not recur with or without swap; the console level is the other thing that changed,
and the run was too small to say which mattered. Not isolated.

**`oom_score_adj` by pod (measured in `/proc/<pid>/oom_score_adj`, per container process):**

| Pod | QoS | adj | Note |
|---|---|---|---|
| `guar` (cpu and memory requests equal limits) | **Guaranteed** | **-997** | survived all three runs, 0 restarts |
| test pod, request 16 Mi | Burstable | 996 | `1000 - 1000 * request / 3915 MiB` |
| test pod, no resources | BestEffort | 1000 | |
| CoreDNS (stock) | Burstable | 983 | killed in runs 1 and 2 |
| Traefik (stock) | BestEffort | 1000 | `priorityClassName system-cluster-critical` does **not** protect it; killed in run 1 |
| metrics-server, local-path-provisioner, svclb-* (stock) | Burstable / BestEffort | -997 | `system-node-critical`: treated as critical whatever the QoS |

Others: sandbox `pause` -998, k3s-server -999, Docker's containerd -999, dockerd -500, sshd -1000, journald -250,
containerd-shim 1, Docker containers 0 by default. `kubepods.slice/memory.max` was 4106088448 (the whole guest) and every
`memory.low` and `memory.min` 0: the kubelet reserves nothing.

**What it changes:** (1) the victim question from S6 is answered for a guest with swap: the kernel kills stock BestEffort and
Burstable pods, and a Guaranteed pod and the k3s, Docker and sshd daemons survive. A Docker module needs a positive adj
(500 or more was enough here) and a limit; an unlimited one at adj 0 costs Traefik and CoreDNS a restart each (about 47 s to
Ready) and the box about 35 to 40 s of ssh silence. (2) Bothy's core pods must be **Guaranteed** (-997, measured) or
`system-node-critical`; `system-cluster-critical` is not enough. (3) Swap kept the guest reachable and turned an instant kill
into a 30 to 80 s thrash (SwapFree reached 0 to 6 MiB, load 12 to 20): recommended, not required. Still not measured: the
cause of the S6 wedge, any WSL kernel, adj values above 500, `swappiness` other than 60, and more than two runs.

### S16: Pod Security Admission plus ValidatingAdmissionPolicy on the bundled apiserver. Result: PASS (both work; needs no extra flags beyond the config file)

Tested on k3s v1.37.2+k3s1 (Kubernetes v1.37.2). **Stock first:** the default level is `privileged`: a pod with `hostPort` in a fresh namespace was
created with no warning. `kubectl api-resources` lists `ValidatingAdmissionPolicy`, `...Binding` and `MutatingAdmissionPolicy`
at `admissionregistration.k8s.io/v1` with no flags. Configuration, in `/etc/rancher/k3s/config.yaml`:

```yaml
kube-apiserver-arg:
  - admission-control-config-file=/etc/rancher/k3s/psa.yaml
```
```yaml
# /etc/rancher/k3s/psa.yaml (PodSecurity plugin; audit and warn are restricted too)
apiVersion: apiserver.config.k8s.io/v1
kind: AdmissionConfiguration
plugins:
- name: PodSecurity
  configuration:
    apiVersion: pod-security.admission.config.k8s.io/v1
    kind: PodSecurityConfiguration
    defaults: {enforce: restricted, enforce-version: latest, audit: restricted, audit-version: latest, warn: restricted, warn-version: latest}
    exemptions: {usernames: [], runtimeClasses: [], namespaces: [kube-system]}
```

After `systemctl restart k3s` (readyz ok, stock pods and Traefik unaffected) one pod per case, created with `kubectl apply`:

| Pod | `bothy-mod` (no labels: the default, restricted) | `bb-baseline` (label enforce=baseline) | `kube-system` (exempt) | `edge-priv` (label enforce=privileged) |
|---|---|---|---|---|
| `hostPort` | **refused** | **refused** | created | created, with a restricted warning (a second one stayed Pending only on the port clash) |
| `hostNetwork: true` | **refused** | **refused** | created | created |
| `hostPath` volume | **refused** | **refused** | created | created |
| `privileged: true` | **refused** | **refused** | created | created |
| compliant (non-root, drop ALL, seccomp) | created | created | created | created |

**PSA baseline does refuse `hostPort`** (verified, not assumed). Exact errors, namespace `bb-baseline`:

```
Error from server (Forbidden): ... pods "t-hostport" is forbidden: violates PodSecurity "baseline:latest": hostPort (container "c" uses hostPort 18085)
... violates PodSecurity "baseline:latest": host namespaces (hostNetwork=true)
... violates PodSecurity "baseline:latest": hostPath volumes (volume "h")
... violates PodSecurity "baseline:latest": privileged (container "c" must not set securityContext.privileged=true)
```
and in `bothy-mod` the same four under `restricted:latest` (with the extra `allowPrivilegeEscalation`, `capabilities`, `runAsNonRoot`
and `seccompProfile` clauses, which the bare test pod also violates). The exempt namespace ran all five pods, and the hostNetwork
Traefik of S5d kept running there. A second hostPort pod on the same port in `edge-priv` stayed `Pending` (the scheduler's
host-port check).

**Namespace labels override the default** (`edge-priv`, and `bothy-mod` after `kubectl label ns bothy-mod
pod-security.kubernetes.io/enforce=privileged`: a privileged pod was created). So PSA defaults stop mistakes, not someone who can edit
Namespaces; that is the "nothing but the core operator may change namespace labels" rule of `security-model.md` 6.2, still untested.

**ValidatingAdmissionPolicy to refuse `hostPort` specifically**, immune to that relabel because the binding selects by the immutable
`kubernetes.io/metadata.name`:

```yaml
spec: {failurePolicy: Fail, matchConstraints: {resourceRules: [{apiGroups: [""], apiVersions: [v1], operations: [CREATE, UPDATE], resources: [pods]}]},
  variables: [{name: cs, expression: "object.spec.containers + (has(object.spec.initContainers) ? object.spec.initContainers : [])"}],
  validations: [{expression: "variables.cs.all(c, !has(c.ports) || c.ports.all(p, !has(p.hostPort) || p.hostPort == 0))", reason: Forbidden,
    message: "hostPort is refused outside kube-system: publish through a Docker module port or the Traefik edge"}]}
binding: validationActions [Deny, Audit]; matchResources.namespaceSelector matchExpressions {key: kubernetes.io/metadata.name, operator: NotIn, values: [kube-system]}
```

Served on the first apply (`status.typeChecking {}`, no warnings). Results: `edge-priv` (PSA privileged): `pods "vap-hp" is forbidden:
ValidatingAdmissionPolicy 'bothy-no-hostport' with binding 'bothy-no-hostport' denied request: hostPort is refused outside kube-system: publish
through a Docker module port or the Traefik edge`. `kube-system`: hostPort pod created. In `bothy-mod` relabelled privileged: the privileged pod
was created and the **hostPort pod refused** by the policy. A **Deployment** with a hostPort is accepted by the API (`deployment.apps created`, 0/1); the
denial appears when the ReplicaSet creates the pod (`FailedCreate ... denied request: hostPort is refused ...` in `kubectl describe rs` and events), so a controller-made
pod fails later and quietly. After a k3s restart both objects and the PSA config were still in force.

**What it changes:** `security-model.md` 6.2's ASSUMPTION (the bundled apiserver serves VAP with no extra flags) is **settled for
v1.37.2+k3s1**; the installer writes the two files above before first start. Use PSA for the four host-level cases (it already refuses all four
in `baseline`) and the VAP for what PSA cannot say or what a relabel could undo; put the Job and Namespace rules of 6.2 in further
policies. Not tested: the 6.2 Job and Namespace-label policies, ephemeral containers, `MutatingAdmissionPolicy`, the config surviving a k3s upgrade, a `HelmChart`
installed into a non-exempt namespace, and k3s versions other than this one.

## Lab acceptance of standard, full, mode set and the host layer (2026-12-03)

The "Remaining / lab acceptance" lists of #549, #550, #555, #560 and #562, run on real QEMU guests (Ubuntu 24.04, Docker 29.1.3,
Compose 2.40.3), never on the live box. **Release:** built from `origin/main` at c867421 (plus the fixes named below), three
versions 0.9.0 / 0.9.1 / 0.9.2 (`scripts/build-cli.sh`, `scripts/build-host.sh`, `scripts/gen-release-manifest.py`). The four own
images were built inside the guest and served from a registry on the guest's `127.0.0.1:5000`; third-party images were pulled by
digest from their real registries. 0.9.1's web image differs in `index.html` and `/version.json`; 0.9.2's web image never turns
healthy (the forced failure). Local `--manifest`/`--checksums`, so attestation was skipped by design.

| # | Item | Result | Evidence |
|---|---|---|---|
| 1 | `standard` on lab-mid (2 vCPU, 4 GiB) | **PASS after #564** | Before: every install rolled back (`bothy-alloy-1 is unhealthy`; the installed alloy config had a stray uncommented line). After: exit 0 in 39 s (images cached; 152 s first pull), 12/12 containers up (loki has no healthcheck, the rest healthy), verify by bytes (portal 5193 B, `/version.json`, Loki labels, VM query, node metrics). Files: a note read through `/-/api/files/read` is byte-identical to the file. VM scrapes cadvisor, node-exporter, itself. |
| 1 | bind guard | **PASS** | `--bind 0.0.0.0` without `--expose-unauthenticated`: exit 77, `refusing to bind 0.0.0.0: module(s) logs, metrics ...`, 0 containers created. Also refused on `mode set standard` from a full box on 0.0.0.0 (exit 77, nothing changed). |
| 2 | `full`, fresh guest | **PASS on 8 GiB; FAIL on lab-std (6 GiB)** | lab-std: `fail memory 5372 MiB available, 6080 MiB needed` (#568). lab-full (4 vCPU, 8 GiB): exit 0 in 549 s (pulls; `up --wait` 3 m 17 s). |
| 2 | Keycloak sign-in through oauth2-proxy | **PASS** | From the host with a curl cookie jar through the forwarded ports: `/-/api/prom/query` 401 -> `/oauth2/start` -> Keycloak 26 login form -> POST credentials -> callback -> 200 with data. `--skip-oidc-discovery` with the split login/redeem/jwks URLs works against Keycloak 26. |
| 2 | Headlamp on :8110 behind login | **PASS** | 302 without a session; after the same Keycloak flow (client `headlamp`) 200 `<title>Headlamp`. Starts healthy with the empty kubeconfig. |
| 2 | Grafana shows VictoriaMetrics data | **PASS** | `/api/ds/query` on the provisioned Prometheus data source (`http://victoriametrics:8428`): 4 series (cadvisor, node-exporter, postgres, victoriametrics); 5 dashboards provisioned. |
| 2 | `compose up --wait` with the exited jobs | **PASS** | `keycloak-db-init` and `keycloak-init` `Exited (0)`; `up --wait` ok. |
| 2 | VM with an empty `scrape.d` | **PASS** | After `mode set standard` `scrape.d/` is empty; VM healthy, verify query ok, no scrape.d error in its log. |
| 3 | `mode set` standard -> full -> standard, data kept | **PASS** (one wart, #569) | On lab-full: full -> standard (51 s) -> full (92 s) -> standard (46 s). Kept: a postgres marker row, a Grafana folder, the notes, the Keycloak user (sign-in works again with the same password). Going back to full needed `--box-ip`/`--login-email` again (#569). |
| 3 | forced failure rolls back | **PASS** | standard -> full with `grafana.db` made unreadable in its kept volume: `container bothy-grafana-1 is unhealthy`, rolled back to the 9 standard modules, verified by bytes, receipt `standard`/`complete`, no full container left. |
| 4 | `bothy host install`, timers fire | **PASS** | Units only under `<root>/host/current` (no checkout path). Collector timer fired every ~30 s (exit 0). Backup timer shortened by a drop-in to `*:0/2`: fired, archived VM snapshot, Loki, alloy, `.env`, state. |
| 4 | backup restores | **PASS after #565** | Before: `restore.sh victoriametrics` refused (`container 'victoriametrics' does not exist`). After: VictoriaMetrics (2392 series), Loki (labels answered) and state (5 files byte-identical) restored with no overrides. Notes folder is in no backup set (#570). |
| 4 | `bothy update` swaps `host/current` | **PASS after #566** | Before: `fail memory 2920 MiB available, 3072 MiB needed` (the gate counted the running stack again). After: 0.9.0 -> 0.9.1 in 7 s, `current=0.9.1 previous=0.9.0`, portal carries 0.9.1's marker. |
| 4 | forced failed update rolls back | **PASS, bookkeeping bug (#567)** | 0.9.1 -> 0.9.2 failed at verify (502) after 109 s, rolled back to 0.9.1 verified by bytes, `current -> 0.9.1`. But `previous` was left on 0.9.1 and the 0.9.0 copy deleted; fixed in #567 (unit-tested, not re-run in the lab). |
| 4 | `bothy host remove` leaves no unit | **PASS** | 0 unit files, 0 timers, 0 `*bothy*` files under the systemd user dir; host code and backups kept. |

**Memory measured.** standard on lab-mid: guest `used` ~900 MiB, container RSS sum 278 MiB against 2048 MiB of limits;
`MemAvailable` 3295 MiB before install, ~2950-3000 after. full on lab-full: guest `used` 2043 MiB; keycloak 588 MiB (limit 1024),
grafana 416 (512, already 81%), postgres 69 (1024), alloy 68, VM 59, loki 57, headlamp 44, the rest under 25 each. Host cost per VM
is the profile's RAM plus QEMU overhead (lab.sh's gate).

**Lab changes:** `lab-full` (4 vCPU, 8 GiB, ssh 2225) is the smallest profile `full` installs on. Not proven here: a `postgres`
restore on an installed full box; `bothy update` of a full box; the first real GitHub release (#538's updater); a release raising a
running service's limit (#566 does not count it).

## Lab acceptance of the cluster tier, #561 (2026-12-04)

Release 0.9.0 built from `feat/cluster-tier` (b336e09 plus a VERSION commit) as in the section above: own images built in the guest
and served from its `127.0.0.1:5000`, local `--manifest`/`--checksums`. Guest: lab-full (4 vCPU, 8 GiB), Ubuntu 24.04, Docker 29.1.3,
**minikube v1.39.0 with the docker driver inside the guest** (profile `labk8s`, `--memory=2000 --cpus=2`, node 192.168.49.2 on
docker network `labk8s`), kubectl v1.37.3, helm v3.19.0.

| Step | Result | Evidence |
|---|---|---|
| `install --mode full` | **PASS** | exit 0 in 184 s, verified by bytes (the first try hit a registry TLS timeout during a parallel download and changed nothing). Installed before minikube: the RAM gate (6080 MiB) would not pass with the cluster running on 8 GiB. |
| `module add cluster` without inputs | **PASS** | exit 64, lists `--cluster-network` and `--cluster-address`, nothing changed. |
| `module add cluster --cluster-network labk8s --cluster-address 192.168.49.2` | **PASS** | exit 0 in 35 s, "0 MiB of limits, health verified by bytes". The installed `compose.yml` has 0 lines naming `thales-scc` or `192.168.49`; the network is `external` with `name: ${KUBE_NETWORK:?...}`, and `.env` has `KUBE_NETWORK=labk8s`, `KUBE_NODE=192.168.49.2`. VictoriaMetrics is on `devnet` and on `labk8s` (192.168.49.3). |
| `host install --with cluster --cluster-profile labk8s` then the token unit | **PASS** | `bothy-cluster-auth.timer` enabled, the minikube system unit printed as `sudo install`. One start of `bothy-cluster-auth.service`: kube-state-metrics installed by helm, `bothy-browse` applied, kubeconfig written (server `https://192.168.49.2:8443`), kubelet token written (600, the user's). bothy-ops' account was skipped: `thales-dev thales-pre-prod` are not in this cluster. `bothy host status` exit 0. |
| kube-state metrics reach VictoriaMetrics | **PASS** | `up{job=~"kube.*"}` = 1 for `kube-state-metrics`, `kubelet` and `kubelet-cadvisor`, all `cluster="labk8s"`. `count(kube_pod_info)` 9, node `labk8s` Ready=1, 27 pod cAdvisor series. (The kubelet jobs read 0 for one scrape before the token existed.) |
| Headlamp shows the cluster | **PASS** | Before login, :8110 returns 302. After the Keycloak flow (client `headlamp`), `<title>Headlamp`, `/config` returns `["labk8s"]`, and `/clusters/labk8s/api/v1/namespaces` lists `bothy, default, kube-node-lease, kube-public, kube-system, monitoring`. Secrets in `bothy` return 403 (`view` role). |

Not proven here: bothy-ops' kube verbs on an installed box (its catalog names the dev box's `thales-*` namespaces, so its account was
skipped), the `bothy-minikube` system unit at boot (printed, not installed), and a cluster rebuild re-minted by the timer.

## Lab proof of `bothy migrate`, #539 (2026-12-04)

A checkout-run box moved onto an installed `full` release and back, on lab-full (4 vCPU, 8 GiB, Ubuntu 24.04, Docker 29.1.3,
`just` 1.56). **Checkout:** a clone of `origin/main` at 7d000dd in `~/stacks`, `.env` from `.env.example` with `BOX_IP=10.0.2.15`,
brought up with `just up` (17 containers, 21 with the exited jobs). **Data seeded on the checkout:** a note in `~/claude-notes`, a
postgres row (`lab_marker`), a Grafana folder (`lab-migrate-539`), and the Keycloak seed user (signed in through oauth2-proxy before
and after each step). **Release:** 0.9.0 / 0.9.2 built from `feat/migrate` as in the sections above (own images in the guest
registry, local `--manifest`/`--checksums`; 0.9.2's web image never turns healthy). No cluster overlay ran in this guest.

| Step | Result | Evidence |
|---|---|---|
| `migrate --dry-run` | **PASS** | exit 0. Lists 17 running containers in 5 projects, 5 volumes to adopt (and `monitoring_promtail_positions` kept unused), 6 secrets to import and 2 to generate (names only), 6 live-state copies with sizes, ports 80/3000/8090 kept, 6 closed, 8110 new. A snapshot of the checkout's files, the state and config dirs, the notes, `docker ps -a`, volumes and user units is byte-identical before and after (sha256 `df05d87f`, 1108 lines). |
| first real run | **FAIL, fixed** | install's preflight refused: `a Docker Compose project named "bothy" already exists` (the checkout's apps project has the installed stack's name). Migrate restored the checkout and verified it (17 running, portal the same 5193 bytes). Fix: after the stop, migrate removes that project's containers (containers only, never a volume); the way back recreates them with `just up-apps`. The run did take the backup first (`just backup`, none was fresh). |
| second real run | **FAIL at sign-in, fixed** | exit 0 in 98 s and the data was there, but every sign-in died at Keycloak `invalid_redirect_uri`: the adopted realm (imported from the checkout's file) knows `http://BOX_IP/oauth2/callback`, the installed edge sends `http://BOX_IP:80/oauth2/callback`; and its `headlamp` client was disabled without a secret. Fix: after the install migrate adds the installed redirect URI (keeping the old one) and enables `headlamp` with the installed secret over Keycloak's admin API, records it, and the way back undoes it. |
| migrate (from a reset install root) | **PASS** | exit 0 in 73 s: release verified, images pulled while the checkout served, fresh backup used, 17 stopped, 7 `bothy`-project containers removed, 6 copies each verified by sha256, `install --mode full --import-env`, realm reconciled, 5 volumes mounted by `bothy-*`, 6 secrets equal to `.env` by sha256, issuer `http://10.0.2.15:8090/realms/devbox`. Receipt `full`/`complete`, `migrated_from` set. |
| data and sign-in on the installed box | **PASS** | postgres row from `bothy-postgres-1`; Grafana folder listed; the master key equal; Settings healthy on the copied store. Keycloak sign-in through oauth2-proxy (`redirect_uri=...:80/oauth2/callback`) -> 200, and the note read through `/-/api/files/read` is byte-identical to the file. Headlamp on :8110: sign-in (client `headlamp`) -> 200. |
| `migrate --back` | **PASS** | exit 0 in 73 s: installed `compose down` (volumes kept), receipt aside, 11 containers `docker start`ed, 6 recreated by `BOTHY_UP_NO_BUILD=1 BOTHY_IMAGE_TAG=7d000dd... just up-apps`, 17 running and healthy, realm clients as before, portal the same 5193 bytes (sha256 `2baada77`). |
| data and sign-in on the checkout again | **PASS** | postgres row, Grafana folder, sign-in with `redirect_uri=http://10.0.2.15/oauth2/callback` -> 200, note byte-identical. The checkout's files and notes are unchanged across migrate and back (the snapshot's file lines are equal). |
| forced failure (0.9.2) | **PASS** | exit 1 in 150 s: `container bothy-bothy-web-1 is unhealthy`; install rolled its stack back, then migrate restored the checkout: 17 running and healthy, portal the same 5193 bytes, sign-in and data as before, the record `restored` with the error, and the receipt `--back` had put aside still the 0.9.0 one. |

**Changed after this run (owner decision on #579):** the notes are no longer copied. The files module gained an optional
`directory` input, `NOTES_DIR` (`--notes-dir`), bound `${NOTES_DIR:-./bothy-files/notes}:/repos/notes:ro`; migrate passes the
checkout's `NOTES_ROOT`, records it (`notes_bound`), and `--back` has nothing to undo there. In the run above the notes row was a
copy (`notes 1 file(s) ... ok`); the bind is proven by fake-daemon tests (the installed `.env` names the original folder, nothing
is copied, the folder is byte-identical across migrate and back), not re-run in the lab. Reading a note through Files on the
installed box therefore now reads the original file.

Seen, not changed: Compose warns `volume "monitoring_loki_data" already exists but was created for project "monitoring"` for each
adopted volume (a warning only; the install's adoption is by name). Not proven here: `--host` replacing the checkout's user units (no
units ran in this guest; unit-tested), a checkout with a running cluster overlay (unit-tested; #575's own lab covers the module),
system units (only printed), and a box whose Keycloak admin password differs from `DEV_LOGIN_PASSWORD` (refused, unit-tested).

## Lab acceptance of cluster tier parity, #576 (2026-12-04)

Release 0.9.0 built from `feat/cluster-parity` (6f19dbe plus a VERSION commit), as in the #561 section: the own images were built in the
guest and served from its `127.0.0.1:5000`, with local `--manifest`/`--checksums`. Guest: a fresh lab-full (4 vCPU, 8 GiB), Ubuntu 24.04,
Docker from apt, minikube v1.39.0 (docker driver, profile `labk8s`, `--memory=2000 --cpus=2`, node 192.168.49.2), kubectl v1.37.3, helm
v3.19.0. In the cluster: namespace `lab-dev`, ConfigMap `thales` (`LOG_LEVEL`, `CORS_ORIGIN`), and a Deployment whose container is
named `postgres`, logging one line every 5 s.

| Step | Result | Evidence |
|---|---|---|
| `install --mode full`, then `minikube start` | **PASS** | exit 0. Installed before the cluster (the memory rule this PR documents). |
| `module add cluster --cluster-network labk8s --cluster-address 192.168.49.2 --cluster-namespaces lab-dev` | **PASS** | exit 0 in 29 s, verified by bytes. `.env` has `KUBE_NAMESPACES=lab-dev`. bothy-ops has `KUBE_NAMESPACES=lab-dev` and `/settings-run/settings.sock` (read-only). The store's `settings/` and `run/` are still 0700. Alloy runs `/etc/alloy` and is healthy. |
| `host install --with cluster --cluster-profile labk8s`, then the token unit | **PASS after two fixes** | `host.env` has `BOTHY_COLLECTOR_K8S_CONTEXT=labk8s`. First runs: exit 1. (a) The generated can-i rows expect `list routes.route.openshift.io` = yes, which a plain minikube does not serve. Both probe functions now report a granted kind the cluster does not serve as `n/a`. (b) Before the first run, `cat` of the not-yet-written pod-log files failed under `pipefail`. After the fixes: exit 0. bothy-ops' Roles are in `lab-dev`, every can-i row ok. The pod-log token is written, `kubernetes.alloy` is copied in, "Alloy reloaded". The collector's kubeconfig is written, and its first call succeeds. A second run does not reload Alloy (nothing changed). `bothy host status` exits 0. |
| Pod logs in Loki | **PASS** | `{namespace="lab-dev"}` returns the Deployment's lines with labels `cluster="labk8s"`, `job="kubernetes-pods"`, `k8s_container="postgres"`, `namespace`, `pod`. There is no `container` or `instance` label, and `{container="postgres", namespace=~".+"}` is empty. 10 pod streams, all `cluster="labk8s"`. The Alloy log has 0 errors. |
| Collector | **PASS** | `bothy-collector.service` exit 0, with no "kubeconfig is absent" warning. `projects.json` names `lab-dev` and the `logger` deployment. |
| ConfigMap editing from the console API | **PASS** | Through the Keycloak login (oauth2-proxy cookie jar): `/-/api/kube/catalog` lists `namespaces: ["lab-dev"]`. `/-/api/settings/locks` shows all six configmap categories open (v1) and the seven env categories locked. `patch-key LOG_LEVEL=debug` returns 200. `patch-key CORS_ORIGIN` (category `address`, open by default) returns 200. The same in `thales-dev` returns 403 "acts on lab-dev only". After an admin locks `address` through `PUT /-/api/settings/lock`, `CORS_ORIGIN` returns 403 and `LOG_LEVEL` still returns 200. After unlocking, `CORS_ORIGIN` returns 200 again. kubectl shows the values. |

The VM was destroyed afterwards.

## Dress rehearsal of this box's cutover, #541 (2026-12-04)

Goal: move a checkout-run box shaped like the live one onto the installed `full` mode, using the **real published release v0.4.0**.
- No local `--manifest`.
- The images came from ghcr.io and the upstream registries, by digest.
- The host asset came from the GitHub release.
- The binary was checked three ways: `checksums.txt` against the pin of #586, the archive against `checksums.txt`, and `gh attestation verify`.

The runbook this produced is [`docs/kb/runbook-cutover.md`](../../kb/runbook-cutover.md) (#542).

**Guest:** lab-full (4 vCPU, 8 GiB), Ubuntu 24.04, Docker 29.1.3, Compose 2.40.3, `just` 1.56 (the live box's version: 1.43 cannot read the justfile), minikube v1.37.0 with k8s v1.35.1, kubectl, helm 3.19.

**Shaped like the live box.** Its shape was learned by read-only inspection of the box: `docker ps`, volume and network names, `.env` key names (never values), unit names, the notes layout and the cluster's namespaces.
- **Checkout:** `~/stacks` on `main` at the v0.4.0 tag (599b22e, as the live box was), clean.
- **`.env`:** the live key set. `KEYCLOAK_ADMIN_USER`, `PUID` and `PGID` are absent. `BOTHY_BACKUP_MIRROR`, `OAUTH2_CLIENT_ID`/`_SECRET`, `WIKI_DB_PASSWORD` and `OCI_NODE` are set, with values generated in the guest. There is a placeholder `monitoring/oci-auth.env`.
- **Bring-up:** `just bootstrap`, the five cluster token recipes, `just up` (332 s, builds included), `just up-headlamp` and `just admin-client`. That is 22 running containers, as on the box, plus a non-compose `bothy-sonarqube` on `127.0.0.1:9111` and a random-named container.
- **Cluster:** profile `thales-scc` with **only `thales-pre-prod`**: the live cluster has no `thales-dev`, while the checkout's catalog names both. ConfigMap `thales`, and a deployment `backend` that logs every 5 s. `just kube-token` refuses while a catalog namespace is missing, so the token was minted with `thales-dev` present and the namespace deleted afterwards. That leaves a Role in `thales-pre-prod` only, as on the box.
- **Units:** the live box's system units, rendered for the guest user: `stacks-backup`, `bothy-inventory`, `bothy-updater{,.path,-auto}`, `bothy-updates-discover` and `minikube.service` (enabled, running `scripts/minikube-node-ip.sh` from the checkout). Also the user unit `bothy-collector.timer`, and `just install-updater`.
- **Notes:** `~/claude-notes`, a git repo with the live folder layout and dummy content.
- **Data:**
  - a postgres row;
  - a Grafana folder;
  - Keycloak users: the owner with viewer, editor, operator, admin and shell; an editor (viewer + editor); a viewer;
  - a note written through Files by the editor;
  - `LOG_LEVEL` changed through the console as the owner;
  - `just backup` (with the mirror).

Downtime was measured from inside the guest: the portal (`:80`, status and bytes), Grafana (`/api/health`) and Keycloak (realm discovery), polled once a second. "Longest" is the longest continuous failure. "Window" runs from the first failure to the last: the portal flaps while the edge and web come up.

| # | Step | Result | Time | Downtime (longest / window) | Evidence |
|---|---|---|---|---|---|
| 0 | `sh scripts/install.sh` (v0.4.0) | **FAIL, fixed in #593** | - | none | gh installed but not logged in: refused with "the sha256 matched but gh attestation verify did not" (misleading). The binary was then installed with the same three checks by hand. The attestation was checked with `gh attestation verify --bundle` (bundle from the public attestations API) in the guest and with a logged-in `gh attestation verify` on the host. Result: `bothy 0.4.0 (commit 599b22e13128)`. |
| 1 | `migrate --dry-run` | **PASS** | 0 s | none | A snapshot (1181 lines) of the checkout files, state, config, notes, containers, volumes and units is identical before and after. It refused for two reasons: the enabled updater system units `bothy-updater.path` and `bothy-updater-auto.timer`. It printed the `sudo systemctl disable --now` list. It found 5 volumes to adopt, 8 secrets to import, `KUBE_CONFIGMAP` and `KUBE_NAMESPACES` from the catalog, the notes bound, and ports 80/3000/8090/8110 kept with 3100/5432/8082/8100/8428/9100 closed. It also said that Files is read-only in full, which is wrong (#594). |
| 2 | first real `migrate --host` | **FAIL, restored; fixed in #592** | 102 s | portal 24 s, Grafana 26 s, Keycloak 57 s | `FAILED at copy BOTHY_MONITORING_SECRETS: open .../monitoring/kube-auth/token: permission denied`. `gen-kube-prom-token.sh` writes it 600 and owned by uid 65534, and **the live box's token is the same**. Restore: 19 containers, 6 recreated by `just up-apps`, the portal the same 5193 bytes. Afterwards the checkout passed the full verification (sign-in for 3 users, data, ConfigMap, pod logs, Headlamp). |
| 3 | `migrate --host --cluster-namespaces thales-dev,thales-pre-prod` (after `sudo chown` of the token) | **PASS** | 104 s | portal 16 s / 63 s, Grafana 26 s, Keycloak 82 s | 9 copies verified. `install --mode full plus cluster` took 1 m 26 s for `up`. The realm was reconciled. 5 volumes are mounted by `bothy-*`, and the 8 secrets are equal by sha256. The preflight memory check passed with 6527 of 6080 MiB, with minikube running. |
| 3a | installed box: sign-in, data, metrics | **PASS** | | | Owner, editor and viewer sign in (200). The postgres row is in `bothy-postgres-1`, and the Grafana folder is there. Grafana sees VictoriaMetrics (10 targets up, `kube-state-metrics`, `kubelet` and `kubelet-cadvisor` = 1). |
| 3b | notes editing as editor | **PASS** | | | Anonymous 401, viewer 403, editor 200. The file changed in `~/claude-notes` (owner `lab:lab`, shown in `git status`), and a snapshot was taken. Files roots: `notes:rw` only. |
| 3c | ConfigMap edit | **PASS** | | | `patch-key LOG_LEVEL`: viewer 403, editor 403, owner (operator) 200. kubectl shows the value. The catalog says `thales-pre-prod` and `thales`. |
| 3d | pod logs | **PASS after a manual step (#587, #591)** | | | The console's logs action works (200). Loki got no `job="kubernetes-pods"` streams until the `cluster` host group was installed. Its first run said "Alloy is not running" (a lab artifact: the user manager predated the docker group) and never retried, so a manual HUP was needed. After that: streams `cluster="thales-scc"`, `k8s_container="busybox"`. |
| 3e | Headlamp | **PASS** | | | `:8110` gives 302 anonymous. Viewer sign-in gives 200 with `<title>Headlamp`. `/config` lists `thales-scc`, and the namespaces include `thales-pre-prod`. |
| 3f | updater status `layout=installed` | **PASS after a manual step (#587)** | | | It reported `layout: checkout` until `bothy host install --with updater,cluster`. After that and one discovery run: `layout: installed`, current 0.4.0, latest 0.4.0. `bothy --json update --check` gives `kind: installed`. |
| 3g | backup runs and covers the notes | **PASS; the mirror is lost (#588)** | 25 s | | `bothy-backup.service` succeeded. `state-*.tar.gz` has `stack/bothy-files/notes/...`, including the edited note ("read from ~/claude-notes (its directory input is set)"). No mirror copy was made until a `BOTHY_BACKUP_MIRROR` drop-in was added. |
| 3h | Settings admin pages | **lost (#589)** | | | `/-/api/admin/{users,credentials,backups,audit}` answer the portal's HTML: there are no routes in full. |
| 4 | `migrate --back` | **PASS** | 82 s | portal 32 s / 63 s, Grafana 35 s, Keycloak 53 s | 14 host-layer user units were removed, and the checkout's collector unit was put back. The receipt was put aside. 19 containers run (6 recreated). The realm clients are as before, and the portal is the same 5193 bytes. It printed the `sudo systemctl enable --now` line. |
| 4a | the checkout works as before | **PASS, one open question** | | | The full verification passes again: data, 3 sign-ins, the note, `LOG_LEVEL` edited, pod logs, Headlamp, Files roots `home/notes/projects/stacks`. Snapshot diff against step 1: containers, volumes and units are identical. The only differences are expected: audit and activity logs, the chowned token, the kept install root and secrets in `~/.config/bothy`, and one anonymous volume left from the installed stack. **Open:** Settings > Users answered 502 (Keycloak 401 for the `bothy-admin` client with a valid `view-users` token; `just admin-client` did not change it). It was not measured before step 2, so whether migrate caused it is not known. The runbook checks it before the window. **Resolved after the rehearsal (#542 follow-up): not migrate.** A fresh lab checkout answered the same 502 before any migrate, and the live box's Traefik log has it on 2026-12-03. Keycloak 26.8 accepts an admin-API token only with scope `kc-admin-api` (its mapper adds the realm's admin API URL to `aud`); `bothy-admin` lacked it (debug log: `Expected audience not available in the token`). `scripts/keycloak-admin-client.sh` now adds it, and Settings > Users answered 200, and again after `migrate` and `--back`. |
| 5 | migrate again (`--cluster-namespaces thales-pre-prod`) | **PASS** | 78 s | portal 17 s / 79 s, Grafana 26 s, Keycloak 53 s | It resumed with the host groups remembered (`core`, `cluster`, `updater`). With only the existing namespace, `cluster-auth` manages bothy-ops' account; with `thales-dev` listed it had skipped it ("its namespaces are not in this cluster"). The copied token kept working either way. |
| 6 | `migrate --back` again | **PASS** | 91 s | portal 26 s / 110 s, Grafana 25 s, Keycloak 60 s | As in step 4. |
| 7 | forced failure: the Keycloak master admin password differs from `DEV_LOGIN_PASSWORD` | **PASS (restored); the dry run missed it (#590)** | 172 s | portal 27 s / 162 s, Grafana 26 s / 103 s, Keycloak 71 s / 145 s | The dry run gave exit 0 with no refusal. The real run failed at the install's `up`: `keycloak-init` exited 1 (twice), reported only as `docker compose --project-name: exit status 1`. The installed stack was brought down, the receipt put aside, the checkout restored and verified (19 running, the same 5193 bytes), and the full verification passed. |
| 8 | final migrate | **PASS** | 74 s | portal 17 s, Grafana 26 s, Keycloak 51 s | The full verification passed on the installed box: sign-in, note edit as editor, ConfigMap edit, pod logs (12 lines in 30 s), Headlamp, metrics, `layout: installed`. The backup covers the notes. `bothy host status` exit 0. |
| 8a | `bothy-minikube.service` replaces `minikube.service` | **PASS** | 58 s | none | The printed `sudo install` was followed by disabling `minikube.service` and `enable --now bothy-minikube.service`. The node is Ready, and the unit is active. **The live box needs more:** its minikube, kubectl and helm are under mise, not on the unit's PATH (see the runbook). |

The VM was destroyed afterwards. The scripts are in `~/lab/build-541/scripts` (outside the repo).

**Memory** (full + cluster, installed, idle): keycloak 565 MiB, grafana 286, victoriametrics 95, alloy 75, loki 67, postgres 51, headlamp 46, traefik 30, the rest under 20 each. The minikube node used 916 MiB. Guest `used`: 2829 MiB of 7941.

**The end-to-end verdict:** with the shipped v0.4.0, the migrate of a box shaped like the live one **does not pass unaided**. It fails (and restores) at the nobody-owned kubelet token, and it needs `bothy host install --with updater,cluster` afterwards for pod logs and the updater. With the two manual steps it passes every check, the way back passes twice, and a forced failure restores. #592 turns the first manual step into a dry-run refusal. #587 is the second.

## Final cutover rehearsal with v0.4.1, #541 (2026-12-04)

Goal: run [`docs/kb/runbook-cutover.md`](../../kb/runbook-cutover.md) **as written** (origin/main at 376c05c, then 6e8956a once
#601 pinned v0.4.1) with the **published release v0.4.1**, and note every place the text had to be departed from.
- The binary came from `sh scripts/install.sh` after `git pull` (pin #601). Its three checks passed.
- The images came from ghcr.io and the upstream registries, by digest. The host asset came from the release.
- No local manifest, no `--skip-attestation`.

**Guest:** lab-full (4 vCPU, 8 GiB), Ubuntu 24.04. Each tool has the live box's version, at its path:
- Docker 29.6.1 and Compose v5.3.1 (docker-ce);
- `just` 1.56;
- minikube v1.38.1, kubectl v1.36.2 and helm v4.2.3, under `~/.local/share/mise/installs/<tool>/latest`, so 1.8 is exercised;
- gh 2.96 at `/usr/bin/gh`.

**Shaped like the live box** (read-only inspection: containers, volume names, `.env` and `oci-auth.env` key names, unit names
and states, notes layout, the cluster's namespaces and ConfigMap keys; no value was read or copied):
- **Checkout:** `~/stacks` on main, clean. Brought up with `just bootstrap`, the five cluster token recipes, `just up` (312 s,
  builds included), `just up-headlamp`, and `just admin-client` (the fixed script).
- **Containers:** the same 22 running as on the box, plus `bothy-sonarqube` and a random-named one.
- **Token:** the kubelet token is `nobody 600`, as on the box.
- **`.env`:** exactly the live key set (27 keys, including `BOTHY_BACKUP_MIRROR` and `OCI_NODE`), with values generated in the guest.
- **`monitoring/oci-auth.env`:** the live key set and value shapes: a server URL, a JWT-shaped token, and a quoted PEM with literal
  `\n`. The CA was self-signed in the guest.
- **Cluster:** `thales-scc` (k8s v1.35.1) with only `thales-pre-prod`, ConfigMap `thales`, and a deployment `backend` that logs every 5 s.
- **Units:** the live box's system units with the live enabled states (`stacks-backup`, `bothy-inventory`, `bothy-updater{,.path,-auto}`,
  `bothy-updates-discover`, `minikube.service`), the user `bothy-collector.timer`, and `just install-updater`.
- **Notes:** `~/claude-notes`, a git repo with the live layout.
- **Data:**
  - a postgres row and a Grafana folder;
  - Keycloak users: the owner (viewer, editor, operator, admin), an editor and a viewer;
  - a note written through Files by the editor;
  - `LOG_LEVEL` changed by the owner;
  - `just backup` with the mirror.

**Lab-only adaptations** (none changes what the runbook runs):
- **gh.** The guest has no GitHub login and must not get the box's token. `/usr/bin/gh` was a shim: `gh attestation verify FILE
  -R REPO` ran the **real** gh 2.96 with the bundle from GitHub's public attestations API (the same verification), and
  `gh auth token` answered as logged in. Both `install.sh` and `bothy migrate`/`install` verified the attestation through it.
- **`rg` and `fd`** were installed, as the box has them.

Downtime was measured inside the guest with the #541 probe: the portal (status and bytes), Grafana (`/api/health`) and Keycloak
(realm discovery), polled once a second.

| # | Runbook step | Result | Time | Downtime (longest; window) | Evidence |
|---|---|---|---|---|---|
| 1 | 1.1-1.10 preflight | **PASS, one fix** | | none | Checkout clean on `main`; no updater job; `just backup` and the mirror; minikube Running with only `thales-pre-prod`; 1.8's tools under the mise install dirs; portal 5193 bytes; Settings > Users 200 (the fixed admin client). **1.9 as typed from the raw file found nothing:** in `rg`, the table's `\|` is a literal pipe. On the live box (read only) that pattern matches 0 files and `$HOME/stacks|~/stacks` matches 26. The runbook now uses `-e`. |
| 2 | install the binary | **PASS** | | none | `git pull` brought #601; `--dry-run` said `version v0.4.1`; `checksums.txt matches the pin`, the archive matches it, `build provenance verified (gh attestation verify)`; `bothy 0.4.1 (commit 376c05c27d86)`. |
| 3 | dry run | **PASS, text corrected** | 0 s | none | A snapshot (1191 lines) is identical before and after. Refused for the token and the two updater units, and printed the `chown` and `disable --now` lines. Every section matched, except that the runbook expected 8 secrets (10 with `OCI_K8S_*`) and an older "keys left" list. "not migrated" also said `.env BOTHY_BACKUP_MIRROR: ... stops` while the host-layer section said the mirror is carried: fixed in #602. |
| 4 | 4.1 | **PASS** | | none | After the `chown` and `disable --now`: `dry run: nothing was changed`, no refusal. |
| 5 | 4.2 migrate | **PASS** | 136 s | portal 24 s, Grafana 41 s, Keycloak 67 s | The attestation was verified; 4 images pulled before the stop; the fresh backup was used; `up` took 1 m 25 s. The host layer installed core, cluster and updater, and the mirror went into `host.env`. 5 volumes mounted by `bothy-*`, `secrets 10 imported, each equal`, issuer `http://10.0.2.15:8090/realms/devbox`. |
| 6 | 4.3 minikube unit | **PASS** | 51 s | none | `bothy-minikube` active, node Ready; the PATH line holds the mise install dirs. cluster-auth's first run said `cannot ask Docker` (a lab artifact: the guest's user manager predated the user joining `docker`; on the box it holds the group) and `.reload-pending`. The retry printed `Alloy reloaded (pod logs)` and `done` (#591 works). The runbook now says how to retry without waiting an hour. |
| 7 | 5.1-5.14 and the extra checks | **PASS** | | | See "checks" below. |
| 8 | 6 `migrate --back`, then the sudo lines | **PASS** | 88 s | portal 23 s, Grafana 22 s, Keycloak 59 s | 14 host user units removed and the collector unit put back; 19 containers running (6 recreated with `just up-apps`); realm clients as before; portal the same 5193 bytes. `just doctor`: no faults. 1.10 again: 5193 bytes, Settings > Users 200. The snapshot diff against step 3 shows only the expected changes: audit logs, `projects.json`, the chowned token, the kept install root, the disabled `bothy-minikube.service` file, and one anonymous volume. |
| 9 | the checkout as before | **PASS** | | | Sign-in for 3 users, the row and folder, the note (editor 200, viewer 403), `LOG_LEVEL` edited, pod logs in Loki, Headlamp, Settings > Users, Credentials, Backups and Audit 200 (viewer 403), `psql -h 127.0.0.1`. |
| 10 | migrate again (final): 4.1, 4.2, 4.3 | **PASS** | 119 s | portal 21 s (flapping over 71 s), Grafana 33 s, Keycloak 64 s | As in step 5. The host groups were remembered. Every check passed again. `bothy host status` exit 0. |

**Checks on the installed box** (after step 5, and again after step 10):
- 5.1: `kind: installed`, `current: 0.4.1`.
- 5.2: groups core, cluster and updater; 15 units `file ok`; the mirror line; exit 0.
- 5.3: none unhealthy.
- 5.4: `80 200 5193`, `3000 302`, `8090 302`, `8110 302`; 8428, 3100, 9100 and 8082 do not answer; `127.0.0.1:5432` only.
- **Sign-in:** owner, editor and viewer, 200.
- 5.6: the row in `bothy-postgres-1` and through `psql -h 127.0.0.1`; the Grafana folder; Grafana sees VictoriaMetrics (10 targets up).
- 5.6a: Users, Credentials, Backups and Audit 200 for the owner, 403 for the viewer.
- 5.6b: the three `oci-*` data sources are provisioned. Save & test cannot succeed: there is no OCI cluster in the lab.
- 5.7: the editor's note write is 200 and lands in `~/claude-notes` (`git status` shows it); Files roots `notes:rw` only.
- 5.8: the owner's `patch-key LOG_LEVEL` is 200, and kubectl follows; viewer and editor 403.
- 5.9: `{namespace="thales-pre-prod", job="kubernetes-pods"}`: 12 lines in the last minute, `cluster="thales-scc"`, `k8s_container`.
- 5.10: `kube-state-metrics`, `kubelet` and `kubelet-cadvisor` at 1.
- 5.11: the viewer signs in to Headlamp; `/config` lists `thales-scc`.
- 5.12: `layout: installed`.
- 5.13: `stack/bothy-files/notes is read from ~/claude-notes`, `mirror: 4 file(s)`, `done`; 83 (then 99) notes entries in the state archive; the new files are in the mirror.
- 5.14: only disabled or `static` checkout units. The runbook expected "disabled" only; it now names `static` too.

**Memory** (installed full + cluster, idle): guest `used` 2737 MiB of 7941; minikube node 1010 MiB, keycloak 546, grafana 265,
victoriametrics 87, alloy 76, loki 54, postgres 52, headlamp 48.

**Departures from the runbook as written**, each corrected in the runbook:
1. **1.9:** the `\|` alternation is literal in `rg`, so the check was silently empty. 5.13's `rg 'notes\|mirror\|done'` has the same trap.
   Both now use `-e`, and section 1 says how to read a `\|` in a table.
2. **Section 3's expected values:** 10 secrets, not 8. The "keys left in the checkout" list now also has `GRAFANA_ADMIN_EMAIL`,
   `GRAFANA_USER`, `POSTGRES_DB` and `POSTGRES_USER` (defaults on the box, as `full` uses them), and `OCI_NODE` is an input now.
   The `then:` line now names `plus oci-sources,cluster`.
3. **5.14:** the `.service` units are `static`, not `disabled`.
4. **Stale text:** v0.4.1 was "planned" and "not rehearsed"; the "loses" section was conditional on #596, which v0.4.1 carries;
   "144 s" is now 119-136 s; the downtime table gains the v0.4.1 rows.

There were no manual steps beyond the printed `sudo` lines. Nothing failed on the box itself.

**The end-to-end verdict:** v0.4.1 migrates a box shaped like the live one unaided. Every check passes. `--back` restores the
checkout exactly, Settings > Users included. The final migrate passes. The runbook needed the text corrections above, and the
dry run had one wrong line (#602), not a behaviour change. The VM was destroyed afterwards. The guest scripts are in
`~/lab/build-final/scripts`, outside the repo.

## Follow-up spikes these results raise (2026-11-16; S5d, S6b and S16 have since been run, see above)

| ID | Question | Why |
|---|---|---|
| S5d | Do k3s ServiceLB's svclb pods publish through `hostPort`? | **Run: yes, and worse than S5b; hostNetwork Traefik recommended.** `architecture.md` s5 (ASSUMPTION K) |
| S6b | Global OOM on a guest with swap: who dies? | **Run: Traefik and CoreDNS die before an unlimited adj-0 hog; adj 500 kills only the hog; the guest survived.** The S6 wedge did not recur |
| S16 | Does the bundled apiserver serve `ValidatingAdmissionPolicy`, and are the bad cases rejected? | **Run: yes (v1.37.2+k3s1); PSA and VAP both work.** `security-model.md` 6.2 |
| S17 | A real Bothy core (Guaranteed, no hostPort) idle memory on k3s, and a `lab-std` run to confirm the 4 GiB floor | S0 left this open; every core figure is still E |
| S12b | k3s actually starting on a WSL kernel (a WSL host that is not the live box) | S12 and S13 were config and filesystem reads only |
