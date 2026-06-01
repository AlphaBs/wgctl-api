const http = require("node:http");

const socketPath = process.env.WGCTL_SOCKET_PATH || "/run/wgctl/wgctl.sock";
const interfaceName = process.env.WGCTL_INTERFACE || "wg1";

function callWgctl(method, path, body) {
  return new Promise((resolve, reject) => {
    const payload = body === undefined ? undefined : JSON.stringify(body);
    const req = http.request(
      {
        socketPath,
        method,
        path,
        headers:
          payload === undefined
            ? undefined
            : {
                "Content-Type": "application/json",
                "Content-Length": Buffer.byteLength(payload),
              },
      },
      (res) => {
        let data = "";
        res.setEncoding("utf8");
        res.on("data", (chunk) => {
          data += chunk;
        });
        res.on("end", () => {
          let parsed = null;
          if (data !== "") {
            parsed = JSON.parse(data);
          }
          resolve({ statusCode: res.statusCode, body: parsed });
        });
      },
    );

    req.on("error", reject);
    if (payload !== undefined) {
      req.write(payload);
    }
    req.end();
  });
}

module.exports = {
  up: () => callWgctl("POST", `/${interfaceName}/up`),
  down: () => callWgctl("POST", `/${interfaceName}/down`),
  endpoint: (endpoint) =>
    callWgctl("POST", `/${interfaceName}/endpoint`, { endpoint }),
  status: () => callWgctl("GET", `/${interfaceName}/status`),
};
