# Run inside the caller Pod (callers/caller): the router's answers for four kinds of request.
# Each line: the label, the HTTP status, and the start of the body. k2 is an actor that has been suspended.
CERT=/run/router-client
R="curl -sS -o /tmp/body -w %{http_code} --cacert $CERT/router-ca.pem"
R="$R --cert $CERT/credential-bundle.pem --key $CERT/credential-bundle.pem"
URL=https://atenet-router.ate-system.svc/
echo "unknown actor:   $($R -X POST -H 'ate-target-actor: agents/nope' $URL) $(head -c 40 /tmp/body)"
echo "no actor header: $($R -X POST $URL) $(head -c 40 /tmp/body)"
echo "two headers:     $($R -X POST -H 'ate-target-actor: agents/c1' \
  -H 'ate-target-actor: agents/k2' $URL) $(head -c 40 /tmp/body)"
echo "suspended k2:    $($R -X POST -H 'ate-target-actor: agents/k2' $URL) $(head -c 40 /tmp/body)"
