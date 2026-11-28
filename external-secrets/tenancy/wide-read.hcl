# A policy that reads every secret in the mount: what a platform hands a ClusterSecretStore when
# it means to leave the "who reads what" to Kubernetes admission instead of to OpenBao.
path "secret/data/*" { capabilities = ["read"] }
