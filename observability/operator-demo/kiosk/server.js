// A tea kiosk: every visit is one order at the shop. No line of this file knows OpenTelemetry.
const http = require('http');
http.createServer((visit, answer) => {
  const order = http.request('http://front.teashop.svc:8080/order',
    {method: 'POST', headers: {'content-type': 'application/x-www-form-urlencoded'}},
    reply => reply.pipe(answer));
  order.on('error', e => { answer.statusCode = 502; answer.end(e.message + '\n'); });
  order.end('customer=kiosk&tea=assam');
}).listen(8080, () => console.log('{"level":"INFO","msg":"open"}'));
