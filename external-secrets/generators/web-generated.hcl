# The web team may write generated secrets under secret/shop/generated/, for the shop to read.
path "secret/data/shop/generated/*"     { capabilities = ["create", "read", "update"] }
path "secret/metadata/shop/generated/*" { capabilities = ["create", "read", "update"] }
