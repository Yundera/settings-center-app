// Generates testdata/orchestrator-orders.json with the orchestrator's OWN signing
// and encryption (pcs-orchestrator dist/library/migration/order/migrationOrder.js
// and dist/library/identity/pcsToken.js), so the Go receiver is tested against the
// real producer. Regenerate after a contract change (pcs-orchestrator built first):
//   docker run --rm -v <pcs-orchestrator>:/orch:ro -v $PWD:/gen:ro -w /orch node:22 node /gen/gen.mjs > orchestrator-orders.json
import {generateKeyPairSync} from "crypto";
import {generateKeyPair, exportJWK} from "/orch/node_modules/jose/dist/webapi/index.js";
import {encryptForBox, signIdentityBundle} from "/orch/dist/library/identity/pcsToken.js";
import {signMigrationOrder} from "/orch/dist/library/migration/order/migrationOrder.js";

const issuer = "https://issuer.test/service/pcs/auth";
const host = "203.0.113.7";
const {privateKey, publicKey} = generateKeyPairSync("rsa", {modulusLength: 2048});
const signKey = {kid: "sig-1", privateKey};
const hostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHostKeyHostKeyHostKeyHostKeyHostKeyHostKey";
const statusUrl = "https://issuer.test/service/pcs/migration-callback?token=abc123";
const now = Math.floor(Date.now() / 1000);

const start = (jti, notBefore, reason = "owner-request") => ({
  kind: "start", jti, reason, target: "migration@203.0.113.9", targetHostKey: hostKey, statusUrl, notBefore, deadline: 0,
});

const boxKeys = {};
const jwes = {};
async function seal(name, jws) {
  const box = await generateKeyPair("ECDH-ES", {crv: "X25519", extractable: true});
  const pub = await exportJWK(box.publicKey);
  boxKeys[name] = (await exportJWK(box.privateKey)).d;
  jwes[name] = await encryptForBox(jws, {kid: name, jwk: {kty: pub.kty, crv: pub.crv, x: pub.x}});
}

await seal("now", signMigrationOrder(start("order-now-0001", 0), host, signKey, {issuer}));
await seal("now-again", signMigrationOrder(start("order-now-0001", 0), host, signKey, {issuer}));
await seal("notice", signMigrationOrder(start("order-notice-01", now + 48 * 3600, "host-retirement"), host, signKey, {issuer}));
await seal("cancel", signMigrationOrder({kind: "cancel", jti: "cancel-notice-01", cancels: "order-notice-01"}, host, signKey, {issuer}));
await seal("other-host", signMigrationOrder(start("order-other-01", 0), "198.51.100.1", signKey, {issuer}));
await seal("root-target", signMigrationOrder({...start("order-root-001", 0), target: "root@203.0.113.9"}, host, signKey, {issuer}));
await seal("identity", signIdentityBundle({UID: "u"}, host, signKey, {issuer}));

const rsaJwk = publicKey.export({format: "jwk"});
console.log(JSON.stringify({
  issuer, host, now, hostKey, boxKeys, jwes,
  jwks: {keys: [{...rsaJwk, kid: "sig-1", alg: "RS256", use: "sig"}]},
}, null, 2));
