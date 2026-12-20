# gitops-infra

GitOps infrastructure repository.

## What's in this repo

| Directory | Purpose |
|---|---|
| `pulumi/networking/` | Pulumi Go IaC — VPCs, Transit Gateway, Client VPN |
| `pulumi/ops-cluster-iam/` | Pulumi Go IaC — EKS cluster and node roles for the ops cluster, plus the Argo CD capability role |
| `pulumi/ops-cluster-observability/` | Pulumi Go IaC — ops cluster observability data stores: Loki S3 buckets and Pod Identity role, Grafana RDS PostgreSQL |
| `pulumi/app-cluster-iam/` | Pulumi Go IaC — EKS cluster, node and LBC roles for the qa-apps and prod-apps clusters |
| `pulumi/ops-cluster/` | Pulumi Go IaC — EKS ops cluster and its NLBs |
| `pulumi/app-cluster/` | Pulumi Go IaC — EKS qa-apps-cluster and prod-apps-cluster clusters and their NLBs |
| `apps/` | Team application workloads |
| `.claude/skills/` | Claude Code skills for this repo |

### Infrastructure components

- **Argo CD** — AWS-managed EKS capability on the ops cluster, SSO via IAM Identity Center

## Repository structure for teams

Applications follow a Kustomize base + overlays pattern:

```
apps/
└── <team>/
    └── <app>/
        ├── base/                  # Shared manifests (all environments)
        │   ├── deployment.yaml
        │   ├── service.yaml       # Omit if the app has no port
        │   └── kustomization.yaml
        └── overlays/
            ├── dev/
            ├── qa/
            └── prod/
```

**Namespaces** are created automatically: `<team>-dev`, `<team>-qa`, `<team>-prod`.

## Adding a new application

### Option 1 — Claude Code skill (recommended)

Open this repo in [Claude Code](https://claude.ai/code) and run:

```
/new-app
```

The skill will prompt you for team name, app name, container image, and (optionally) a port, then generate all required files and offer to commit.

**Installing the skill:** The skill is bundled in `.claude/skills/new-app/SKILL.md` and is automatically available when you open this repo in Claude Code — no installation required.

### Option 2 — Copy the template manually

```bash
cp -r apps/team-a/example-app apps/<your-team>/<your-app>
```

Then update:
- Namespaces in each overlay (`overlays/*/kustomization.yaml`) from `team-a-*` to `<your-team>-*`
- The image name in `base/deployment.yaml` (no tag — tag goes in overlays)
- The `images[0].name` and `images[0].newTag` in each overlay
- Remove `base/service.yaml` and its entry in `base/kustomization.yaml` if your app has no port

Commit and push.

## Promoting an image

Image tags live in each overlay's `kustomization.yaml` under `images:`, not in `base/deployment.yaml`. This lets environments run independently — dev can have a new build while prod stays on a validated version.

```yaml
# apps/<team>/<app>/overlays/dev/kustomization.yaml
images:
  - name: ghcr.io/org/my-app
    newTag: abc1234   # ← update this to promote
```

**Promotion workflow:**

1. Build and push a new image from your app repo (`ghcr.io/org/my-app:abc1234`)
2. Open a PR updating `newTag` in `overlays/dev/kustomization.yaml` → merge
3. After validating in dev, open a PR updating `newTag` in `overlays/qa/kustomization.yaml` → merge
4. After validating in qa, open a PR updating `newTag` in `overlays/prod/kustomization.yaml` → merge

## Provisioning AWS infrastructure

The underlying network (VPCs, Transit Gateway, Client VPN) is managed by the Pulumi project in `pulumi/networking/`. The cluster IAM roles live in `pulumi/ops-cluster-iam/` and `pulumi/app-cluster-iam/`, the ops cluster's observability data stores (Loki buckets and role, Grafana database) in `pulumi/ops-cluster-observability/`, and the EKS clusters in `pulumi/ops-cluster/` and `pulumi/app-cluster/`. Run networking, then both IAM projects, then `ops-cluster-observability`, then both cluster projects, before the cluster bootstrap steps below.

Three stacks — `ops`, `qa`, `prod` — must be deployed in order:

```bash
cd pulumi/networking

# One-time: set VPN cert ARNs (certs must exist in ACM first)
pulumi stack select ops
pulumi config set --secret networking:vpnServerCertArn arn:aws:acm:...
pulumi config set --secret networking:vpnClientCaArn  arn:aws:acm:...

# Also update networking:opsStackRef in Pulumi.qa.yaml and Pulumi.prod.yaml
# to match your Pulumi org: <org>/networking/ops  (run: pulumi whoami)

# Each stack also needs networking:natGatewayCount and networking:tgwSubnetCidrs
# (see Pulumi.<stack>.yaml). Default tags (Environment, ManagedBy) come from aws:defaultTags.

pulumi stack select ops  && pulumi up   # ~25 min — VPN association is slow
pulumi stack select qa   && pulumi up
pulumi stack select prod && pulumi up
```

Connect the Client VPN with the generated client config (CA, client cert and key for the operator; treat as a secret):

```bash
pulumi stack select ops
pulumi stack output vpnClientConfig --show-secrets > ~/.config/vpn/gitops-ops.ovpn
```

### Clusters

The cluster IAM roles deploy from `pulumi/ops-cluster-iam/` (`ops`) and `pulumi/app-cluster-iam/` (`qa`, `prod`) after networking and before the cluster projects. They are separate from the cluster stacks so the EKS clusters can be destroyed and recreated without deleting the roles they reference. Update `ops-cluster:networkingStackRef`, `ops-cluster:iamStackRef` and `ops-cluster:observabilityStackRef` in `pulumi/ops-cluster/Pulumi.ops.yaml`, `ops-cluster-observability:networkingStackRef` in `pulumi/ops-cluster-observability/Pulumi.ops.yaml`, and `app-cluster:networkingStackRef`, `app-cluster:iamStackRef` and `app-cluster:opsIamStackRef` in `pulumi/app-cluster/Pulumi.<stack>.yaml`, to your Pulumi org.

```bash
cd pulumi/ops-cluster-iam  && pulumi stack select ops  && pulumi up
cd pulumi/ops-cluster-observability && pulumi stack select ops && pulumi up
cd pulumi/app-cluster-iam  && pulumi stack select qa   && pulumi up
cd pulumi/app-cluster-iam  && pulumi stack select prod && pulumi up
cd pulumi/ops-cluster
pulumi stack select ops && pulumi up
cd pulumi/app-cluster
pulumi stack select qa   && pulumi up
pulumi stack select prod && pulumi up
```

Teardown: run `pulumi destroy` on `prod` and `qa` (in `pulumi/app-cluster/`) before `ops` (in `pulumi/ops-cluster/`), because the apps clusters grant the ops Argo CD role access. Destroying a cluster stack leaves its IAM roles in place; destroy an IAM stack only after its clusters are gone. Destroy the observability stack only after `ops-cluster`; its RDS instance has deletion protection, so turn protection off first.

| Stack | VPC CIDR | EKS cluster | Notes |
|-------|----------|-------------|-------|
| ops | 10.0.0.0/16 | `ops-cluster` (ops role: Argo CD, observability, CI/CD) | owns TGW + Client VPN |
| qa | 10.1.0.0/16 | `qa-apps-cluster` (apps role: team workloads) | attaches to TGW |
| prod | 10.2.0.0/16 | `prod-apps-cluster` (apps role: team workloads) | attaches to TGW |

Each cluster has an internet-facing NLB in the public subnets and an internal NLB in the private subnets (TCP 80/443 passthrough to Envoy). On the ops cluster the target groups are instance targets on the Envoy Gateway NodePorts (public Gateway 30080/30443, private Gateway 31080/31443), and the node group's Auto Scaling group registers every node; on qa and prod the target group ARNs are stack outputs for TargetGroupBinding. The NLBs belong to the cluster stacks, so their DNS names and target group ARNs change when a cluster is recreated.

Retrieve the ops cluster kubeconfig after the ops cluster stack deploys:

```bash
cd pulumi/ops-cluster
pulumi stack select ops
pulumi stack output kubeconfig --show-secrets > ~/.kube/ops-config
export KUBECONFIG=~/.kube/ops-config
```

Spoke clusters (qa, prod) only allow the API on 443 from the ops VPC CIDR (10.0.0.0/16); VPN clients reach them through the ops VPC via the Transit Gateway.

## Bootstrap (initial cluster setup)

Argo CD is the AWS-managed EKS capability on the ops cluster, signed in through IAM Identity Center. Clusters are registered by EKS ARN, and applications target them by name. Only the ops stack's private API is reachable, so connect the Client VPN first.

```bash
cd pulumi/ops-cluster

# 1. Point kubectl at the ops cluster
pulumi stack output kubeconfig --show-secrets --stack ops > ~/.kube/ops-config
export KUBECONFIG=~/.kube/ops-config

# 2. Register the ops cluster (reads its ARN from SSM /ops-cluster/arn)
../../scripts/bootstrap-ops-cluster.sh

# 3. qa and prod register automatically: Argo deploys External Secrets, which creates their cluster secrets from SSM
```

## Accessing the Argo CD UI

The URL is hosted by AWS. Get it from the ops stack and sign in through IAM Identity Center. Members of the admin group get the ADMIN role.

```bash
cd pulumi/ops-cluster
pulumi stack output argocdServerUrl --stack ops
```
