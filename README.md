# Distributed Cloud Network Infrastructure

A cloud network built from first principles: an AWS VPC with isolated tiers and routing,
Route 53 DNS, an Nginx edge tier, and Go services that implement the load balancing, L7
routing and DNS behaviour themselves, so each moving part can be run, tested and read.

| Layer | Technology |
|---|---|
| Network topology | AWS VPC, public / private / data subnets across AZs, IGW, NAT, route tables, NACLs, security groups, flow logs, VPC endpoint (Terraform / OpenTofu) |
| Load balancing | AWS Application Load Balancer + target group + listener rules; Go balancer library (weighted round robin, least connections, IP hash, power of two choices) |
| DNS | Route 53 zone, records and health checks (Terraform); a Go authoritative DNS server implementing weighted, failover, multivalue, CNAME and wildcard policies |
| Reverse proxy | Nginx tier (least_conn upstreams, keepalive pools, per-IP rate and connection limits, passive health checks) in front of a Go L7 edge |
| Routing | Host and path routing with prefix stripping in the Go edge; route tables per tier in the VPC |
| Tooling | Go CLI to plan non-overlapping subnets and emit Terraform variables; Go load generator for concurrent connections |

## Architecture

```text
 client ──► Route 53 (weighted / failover / health-checked records)
              │
              ▼
        Application Load Balancer  (public subnets, multi-AZ)
              │
              ▼
   Nginx tier :8000  ── per-IP limits, least_conn, keepalive, passive health checks
              │
              ▼
   Go edge nodes :8080 ── host/path router ──► pool "web"  (weighted round robin)
              │                          ├──► pool "api"  (least connections, /api stripped)
              │                          └──► pool "sessions" (IP hash)
              ▼
        backends (private subnets, ASG behind the ALB target group)
```

Network tiers (see `terraform/modules/vpc`): **public** subnets hold the ALB and NAT gateways and
route to the internet gateway; **private** subnets hold compute and egress through NAT; **data**
subnets have no internet route at all. Security groups chain tier to tier (ALB → app → data), and
a network ACL plus VPC flow logs sit on top.

## Components

| Path | What it is |
|---|---|
| `internal/lb` | Backend pools, four balancing algorithms, active health checks (rise/fall), passive ejection with cooldown |
| `internal/router` | Host + path route table, longest-prefix matching, prefix rewrite |
| `internal/proxy` | The edge: reverse proxy over the router and balancers, retries, connection cap, JSON config |
| `internal/dnsserver` | Authoritative DNS server (`miekg/dns`), zone loader/validator, health-aware record selection |
| `internal/cidr` | Subnet allocator: carves a VPC CIDR into per-AZ, per-tier subnets without overlap |
| `internal/loadgen` | Concurrent request generator and idle-connection holder |
| `cmd/{edge,dnsd,backend,netplan,loadgen}` | Binaries for the above |
| `nginx/` | Nginx edge-tier config |
| `terraform/modules/{vpc,security,alb,compute,dns}` | Infrastructure modules; `terraform/envs/prod` composes them |
| `configs/` | Example edge config and DNS zone |

## Run it locally

Requires Go 1.25+.

```bash
make test                 # go test -race ./...
make build                # binaries in ./bin
make run-local            # 4 backends -> Go edge :8080, and the DNS server on :5300

curl localhost:8080/                 # web pool (weighted round robin)
curl localhost:8080/api/anything     # api pool, /api prefix stripped
curl localhost:8080/sessions/x       # sticky by client IP
dig @127.0.0.1 -p 5300 +short web.svc.internal
dig @127.0.0.1 -p 5300 +short app.svc.internal      # failover record
```

Full stack with Nginx in front (`docker compose up --build`): client → Nginx :8000 → two Go edges
→ backends, with the DNS server on :5300.

Generate load and hold many concurrent connections:

```bash
bin/loadgen -url http://127.0.0.1:8080/ -c 500 -d 20s
bin/loadgen -hold 127.0.0.1:8080 -c 10000 -d 30s     # idle connections
```

## Plan a network and deploy it

```bash
go run ./cmd/netplan -vpc 10.20.0.0/16 -azs us-east-1a,us-east-1b,us-east-1c            # table
go run ./cmd/netplan -vpc 10.20.0.0/16 -format tfvars > terraform/envs/prod/network.auto.tfvars.json

cd terraform/envs/prod
cp terraform.tfvars.example terraform.tfvars      # set region, artifact_url, optional domain + certificate
tofu init && tofu plan && tofu apply              # or terraform
```

`make tf-validate` runs `init -backend=false` and `validate`; `make nginx-test` checks the Nginx config.

## What has and has not been exercised

- Go unit tests (balancers, router, proxy, DNS server, CIDR planner, load generator) pass with the race detector.
- The local stack was run end to end on a laptop: routing, prefix stripping, weighted and IP-hash
  balancing through the edge, and every DNS record policy via `dig`.
- Terraform passes `tofu validate`. It has **not been applied** to a real AWS account, and the
  Docker Compose stack and the Nginx config have not been run here (no Docker or Nginx installed);
  CI runs `nginx -t`.
