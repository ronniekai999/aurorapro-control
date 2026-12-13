// Run inside Homepage with node -e. Only fixed stage names leave the container.
const http = require('node:http');
const { setTimeout: sleep } = require('node:timers/promises');

function local(path) {
  return new Promise((resolve, reject) => {
    const req = http.get('http://127.0.0.1:3000' + path, {
      headers: {Host: process.env.HOMEPAGE_ALLOWED_HOSTS},
      signal: AbortSignal.timeout(2000),
    }, res => {
      res.resume();
      const svg = (res.headers['content-type'] || '').startsWith('image/svg+xml');
      resolve(res.statusCode === 200 && (!path.endsWith('.svg') || svg));
    });
    req.on('error', reject);
  });
}

async function verify() {
  const key = process.env.HOMEPAGE_VAR_AURORA_DASHBOARD_KEY;
  const domain = process.argv[1];
  if (!key || process.env.HOMEPAGE_VAR_DOMAIN !== domain) return 'environment';
  const url = 'https://' + domain + '/api/service/dashboard';
  let stage = 'startup';
  // Homepage can spend minutes adjusting ownership before it starts listening.
  const deadline = performance.now() + 240000;
  while (true) {
    try {
      if (await local('/api/healthcheck')) break;
    } catch {}
    if (performance.now() >= deadline) return stage;
    await sleep(2000);
  }

  // Give the widgets and Aurora their own retry window after HTTP is ready.
  const end = performance.now() + 45000;
  do {
    try {
      for (const name of ['aurora','lumi','store','seerr','tinyauth']) {
        stage = 'icon-' + name;
        if (!await local('/icons/aurorapro/' + name + '.svg')) throw Error();
      }
      stage = 'anonymous';
      const options = () => ({redirect: 'error', signal: AbortSignal.timeout(6000)});
      const anon = await fetch(url, options());
      await anon.body?.cancel();
      if (anon.status !== 401) throw Error();
      stage = 'authenticated';
      const result = await fetch(url, {...options(), headers: {Authorization: 'Bearer ' + key}});
      if (!result.ok) {
        await result.body?.cancel();
        throw Error();
      }
      stage = 'payload';
      if (Array.isArray((await result.json()).streams)) return 'ok';
    } catch {}
    await sleep(2000);
  } while (performance.now() < end);
  return stage;
}

verify().then(stage => console.log(stage)).catch(() => { process.exitCode = 1; });
