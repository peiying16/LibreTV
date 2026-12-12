// Keep the existing NAS Compose command while the Go process owns the queue and playback API.
import { spawn } from 'node:child_process';
const child = spawn(process.env.VOD_BINARY || 'libretv-vod', [], { stdio: 'inherit' });
for (const signal of ['SIGTERM', 'SIGINT'] as const) {
  process.on(signal, () => child.kill(signal));
}
child.once('error', error => { console.error(error.message); process.exitCode = 1; });
child.once('exit', code => { process.exitCode = code ?? 1; });
