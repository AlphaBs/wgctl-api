const http = require("node:http");

const socketPath = process.env.WGCTL_SOCKET_PATH || "/run/wgctl/wgctl.sock";
const interfaceName = process.env.WGCTL_INTERFACE || "wg1";

function callWgctl(method, path) {
  return new Promise((resolve, reject) => {
    const req = http.request(
      {
        socketPath,
        method,
        path,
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
    req.end();
  });
}

module.exports = {
  up: () => callWgctl("POST", `/${interfaceName}/up`),
  down: () => callWgctl("POST", `/${interfaceName}/down`),
  status: () => callWgctl("GET", `/${interfaceName}/status`),
};
