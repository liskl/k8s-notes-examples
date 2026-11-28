# The platform team's ClusterSecretStore may write under secret/platform/ and nowhere else.
path "secret/data/platform/*"     { capabilities = ["create", "read", "update", "delete"] }
path "secret/metadata/platform/*" { capabilities = ["create", "read", "update", "delete"] }
