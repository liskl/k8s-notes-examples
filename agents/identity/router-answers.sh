# Run inside the caller Pod (callers/caller): the router's answers for four kinds of request.
# Each line: the label, the HTTP status, and the start of the body.
# k2 is an actor that has been suspended.
R="curl -sS -o /tmp/body -w %{http_code} --cacert /run/router-client/router-ca.pem --cert /run/router-client/credential-bundle.pem --key /run/router-client/credential-bundle.pem"
echo "unknown actor:   $($R -X POST -H 'ate-target-actor: agents/nope' https://atenet-router.ate-system.svc/) $(head -c 40 /tmp/body)"
echo "no actor header: $($R -X POST https://atenet-router.ate-system.svc/) $(head -c 40 /tmp/body)"
echo "two headers:     $($R -X POST -H 'ate-target-actor: agents/c1' -H 'ate-target-actor: agents/k2' https://atenet-router.ate-system.svc/) $(head -c 40 /tmp/body)"
echo "suspended k2:    $($R -X POST -H 'ate-target-actor: agents/k2' https://atenet-router.ate-system.svc/) $(head -c 40 /tmp/body)"
