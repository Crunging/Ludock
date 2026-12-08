// Read only the rig container: its exit code and the log around a console
// command or shutdown. Every operation on the game goes through Ludock.
import { request } from "node:http";

export function observe(socketPath, container) {
  const get = (suffix) => new Promise((resolve, reject) => {
    const req = request({ socketPath, path: "/v1.44/containers/" + encodeURIComponent(container) + suffix,
      signal: AbortSignal.timeout(30_000) }, (res) => {
      const chunks = [];
      res.on("data", chunk => chunks.push(chunk));
      res.on("error", reject);
      res.on("end", () => res.statusCode === 200 ? resolve(Buffer.concat(chunks)) :
        reject(new Error(`reading ${suffix}: HTTP ${res.statusCode}`)));
    });
    req.on("error", reject);
    req.end();
  });
  const inspect = async () => JSON.parse(await get("/json"));
  return {
    state: async () => (await inspect()).State,
    async logs(since) {
      const { Config } = await inspect();
      const q = new URLSearchParams({ stdout: "true", stderr: "true", tail: "2000" });
      // The fake and Docker both accept Unix seconds with a fractional part.
      if (since) q.set("since", (since / 1000).toFixed(9));
      const buf = await get("/logs?" + q);
      if (Config.Tty) return buf.toString();
      const chunks = [];
      for (let i = 0; i < buf.length;) {
        if (i + 8 > buf.length) throw new Error("incomplete Docker log header");
        const end = i + 8 + buf.readUInt32BE(i + 4);
        if (end > buf.length) throw new Error("incomplete Docker log frame");
        chunks.push(buf.subarray(i + 8, end));
        i = end;
      }
      return Buffer.concat(chunks).toString();
    },
  };
}
