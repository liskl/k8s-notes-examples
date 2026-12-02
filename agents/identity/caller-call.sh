# Run inside the caller Pod: one POST through the router to actor c1, with the router's status and the body.
curl -sS -w '\n%{http_code}\n' --cacert /run/router-client/router-ca.pem \
  --cert /run/router-client/credential-bundle.pem --key /run/router-client/credential-bundle.pem \
  -X POST -H 'ate-target-actor: agents/c1' https://atenet-router.ate-system.svc/
