# A push policy that may not read the metadata. The first push works; the second fails, because before it
# writes over a secret ESO reads its metadata to check that the secret is its own.
path "secret/data/shop/pushed/*"     { capabilities = ["create", "read", "update"] }
path "secret/metadata/shop/pushed/*" { capabilities = ["create", "update"] }
