# external-secrets/

The examples of Field Guide 10, *the External Secrets Operator on kind*, from the Kubernetes Notes zine series.
The book runs the External Secrets Operator v2.15.0 (its chart) on No. 00's kind lab, with OpenBao v2.7.3
(chart 0.30.8) inside the lab as three Raft peers: the only secret store the book reads. It also installs
cert-manager v1.21.3 (for OpenBao's TLS, a dependency only), CloudNativePG 1.30.2 (chart 0.29.2) for chapter
10's database and Reloader v1.4.25 (chart 2.2.21) for chapter 11. Chapter 13's Flux (2.10.1, through the Flux
Operator v0.64.0) only reads this repo over anonymous HTTPS, so the book needs no fork: clone it read-only at
the tag `external-secrets-1.0`.

Every chart and download is held to a checksum and every image is named by digest. **No file here holds a real
secret.** Every value is made up and says so (`made-up-password-1` and the like). The lab makes its own root
token, unseal keys and certificate authority when the book is followed; they stay in the reader's folder, and
the book's printouts show a Secret's keys, lengths and short fingerprints, never a token or a key.

Nothing leaves the lab: no cloud secret manager is called. The names the book uses are under `lab.example`, a
zone that exists only in the lab.

- `install/`: the sha256 sums of the charts, the `bao` and `flux` commands and the Flux Operator's install
  manifest, and a probe.
- `values/`: the charts' values: the operator, cert-manager, OpenBao on Shamir keys, and OpenBao on the
  static seal (chapter 2's auto-unseal).
- `pki/`, `door/`, `openbao/`: chapter 2: the lab's CA and OpenBao's serving certificate, the route and TLS
  policy that put OpenBao behind No. 00's door, and the shop's read policy.
- `first/`: chapter 3: the first SecretStore and the first ExternalSecret.
- `broken/`: chapter 3: the same pair broken one way at a time: a wrong property, a missing key, a policy one
  path short, a role bound to the wrong ServiceAccount, a missing CA, wrong names, a KV v1 mount.
- `fields/`: chapter 4: the ExternalSecret in full: `data`, `dataFrom`, `find`, `rewrite`, versions, decoding,
  refresh, and the creation and deletion policies.
- `templates/`: chapter 5: a config file, a pull secret, a TLS pair, a keystore, labels and merges.
- `tenancy/`, `auth/`, `openbao-provider/`: chapter 6: stores a team owns and stores the platform lends, the
  admission policies that fence them, six ways to log in to OpenBao, and the dedicated `openBao` provider.
- `fanout/`, `kubernetes-provider/`: chapter 7: a ClusterExternalSecret, and the Kubernetes provider reading
  the lab and then a second kind cluster, `east`.
- `push/`: chapter 8: PushSecret and ClusterPushSecret, their policies, and two upstream bugs shown.
- `generators/`: chapter 9: passwords, UUIDs, SSH keys, a ClusterGenerator, rotation and its state.
- `postgres/`, `dynamic/`: chapter 10: a small CloudNativePG cluster, OpenBao's database engine, and logins
  that expire, handed out by the `VaultDynamicSecret` generator.
- `pods/`: chapter 11: Pods that read a Secret as env, as a file and through a subPath, and Reloader.
- `backend/`, `webhook/`: chapter 12: the book's own secrets backend in Go, `lab-secrets-backend` (its own
  README says what it does and how to test and build it), and the Webhook stores, generators and faults the
  chapter gives it.
- `gitops/`: chapter 13: what Flux reads on the second cluster, `gitops`.
- `day2/`: chapter 14: stores and ExternalSecrets for the outages, the upgrade checks and the removal.
- `demo-image/`: the demo image, `external-secrets-demo`: it prints what a Pod sees of a Secret (never a
  value) and holds a PostgreSQL login open (its own README).

The two images are built once, by this repo's `external-secrets-backend` and `external-secrets-demo-image`
workflows, and the manifests name them by digest.

## A note on edition 1.0: chapter 14's clean-up empties the whole lab

The last pages of chapter 14 ("taking the operator off" to "taking everything else off") put the lab back as No. 00 left
it. They are written for a lab that holds only this book, and several of their commands do not stop at what
the book installed. If the lab holds anything else (another field guide's install, an app of your own), read
this before typing them:

- **The Helm loop** uninstalls every release in every namespace except `kgateway`, `kgateway-crds` and
  `cert-manager`, and deletes each release's namespace. Look first with `helm list --all-namespaces`. The
  book's own releases there are `cnpg` in `cnpg-system` and `reloader` in `reloader`, so on a shared lab type
  these in place of the loop:

  ```
  helm uninstall -n cnpg-system cnpg --wait && kubectl delete namespace cnpg-system --wait
  helm uninstall -n reloader reloader --wait && kubectl delete namespace reloader --wait
  ```

- **The namespace loop** deletes `shop`, `billing`, `web`, `platform`, `db`, `backend` and `scratch` with
  everything in them. They are the book's, but the names are common ones.
- **The deletes with `--all --all-namespaces`** remove every ExternalSecret, PushSecret, ClusterPushSecret,
  SecretStore and ClusterSecretStore on the cluster, then every Certificate, and `kubectl delete
  clusterissuers --all` every ClusterIssuer. The book's own cert-manager objects are the ClusterIssuers
  `selfsigned` and `lab-ca` and the Certificates `lab-ca` (in `cert-manager`), `openbao-tls` (in `openbao`)
  and `openbao-client` (in `billing`). On a shared lab, list first (`kubectl get certificates,clusterissuers
  --all-namespaces`) and delete those by name.
- **cert-manager, OpenBao and the operator go too**, with their namespaces and the operator's kinds. If
  something else on the lab needs cert-manager, stop before `helm uninstall cert-manager`; the last page's
  counts will then not match chapter 1's, and that is expected.

On a fresh No. 00 lab that holds only this book, type the pages as printed: the last page's proof passes. A
later edition will name what it removes.
