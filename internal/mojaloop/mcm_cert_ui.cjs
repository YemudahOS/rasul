const fs = require('node:fs');
const crypto = require('node:crypto');
const path = require('node:path');

const build = '/app/server/build';
const output = '/rasul-mcm-ui';
const bundle = 'main.617cbae7.js';
const original = fs.readFileSync(path.join(build, 'static/js', bundle));
const sha256 = data => crypto.createHash('sha256').update(data).digest('hex');
if (sha256(original) !== '0ec0e92aa4ded60a087e5dc2fd393f9be9f598a898119f464730ba9a5bffbcb9') {
  throw new Error('The Connection Manager UI bundle differs from v1.10.0');
}

function replaceOnce(source, before, after) {
  const first = source.indexOf(before);
  if (first === -1 || first !== source.lastIndexOf(before)) {
    throw new Error('The Connection Manager UI does not match the pinned certificate controls');
  }
  return source.replace(before, after);
}

let script = original.toString('utf8');
// The enrollment remains CERT_SIGNED. The API persists the result in validationState.
script = replaceOnce(
  script,
  'label:"Validate Certificate",noFill:!0,onClick:d,disabled:!o||c===Ss.VALID,pending:b',
  'label:o&&s===Ss.VALID?"Certificate Validated":"Validate Certificate",noFill:!0,onClick:d,disabled:!o||s===Ss.VALID,pending:b'
);
script = replaceOnce(
  script,
  'e.filter((e=>[Ss.CERT_SIGNED].includes(e.state))).length>0',
  'e.some((e=>e.certificate&&e.state===Ss.CERT_SIGNED&&e.validationState!==Ss.VALID))'
);
// A successful HTTP response also carries invalid results. Refresh those details without a success toast.
script = replaceOnce(
  script,
  'const{status:r}=await n(Rn.outboundEnrollmentValidate.create({dfspId:e,enrollmentId:t}));rn(r)?(n(Qn()),n(xs())):n(Fn("Generic"))',
  'const{status:r,data:i}=await n(Rn.outboundEnrollmentValidate.create({dfspId:e,enrollmentId:t}));rn(r)?(await n(xs()),i?.validationState===Ss.VALID&&n(Qn())):n(Fn("Generic"))'
);
script = script.replace(/\n\/\/# sourceMappingURL=main\.617cbae7\.js\.map\s*$/, '\n');

const name = `main.${sha256(script).slice(0, 16)}.js`;
const index = replaceOnce(fs.readFileSync(path.join(build, 'index.html'), 'utf8'), '/static/js/' + bundle, '/static/js/' + name);
const scripts = path.join(output, 'js');
fs.cpSync(path.join(build, 'static/js'), scripts, { recursive: true });
fs.writeFileSync(path.join(scripts, name), script, { mode: 0o444 });
fs.writeFileSync(path.join(output, 'index.html'), index, { mode: 0o444 });
