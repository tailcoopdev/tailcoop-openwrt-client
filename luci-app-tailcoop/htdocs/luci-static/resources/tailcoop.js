'use strict';
'require fs';
'require baseclass';

// Shared helpers for the TailCoop LuCI app. Every call goes through rpcd's file plugin
// (/usr/share/rpcd/acl.d/luci-app-tailcoop.json grants `/usr/bin/tailcoop rpc <cmd> *`);
// the helper prints exactly one JSON object, "ok":true or "ok":false,"error":"…".
// LuCI's ubus calls time out at 20s, so rpc commands are designed to return quickly and
// the page polls `status` while the daemon connects in the background.

const BIN = '/usr/bin/tailcoop';

// rpc runs one client command. Its arguments carry the language LuCI runs in: the texts of the
// answer (self-check items, validation and sign-in errors) follow it.
function rpc(cmd, args) {
	return fs.exec(BIN, [ 'rpc', cmd, JSON.stringify(Object.assign({ lang: document.documentElement.lang || '' }, args || {})) ]).then(function(res) {
		let out;
		try {
			out = JSON.parse(res.stdout);
		}
		catch (e) {
			throw new Error(_('Invalid response from the daemon') + ': ' + String(res.stderr || res.stdout || '').trim().slice(0, 200));
		}
		if (out && out.error) {
			const err = new Error(out.error);
			err.data = out;
			throw err;
		}
		return out;
	});
}

function fmtBytes(n) {
	n = Number(n) || 0;
	const units = [ 'B', 'KB', 'MB', 'GB', 'TB' ];
	let i = 0;
	while (n >= 1024 && i < units.length - 1) {
		n /= 1024;
		i++;
	}
	return (i == 0 ? n : n.toFixed(n < 10 ? 2 : n < 100 ? 1 : 0)) + ' ' + units[i];
}

function fmtAgo(sec) {
	sec = Number(sec);
	if (sec < 0 || isNaN(sec))
		return _('No handshake yet');
	if (sec < 60)
		return _('%d s ago').format(sec);
	if (sec < 3600)
		return _('%d min ago').format(Math.floor(sec / 60));
	return _('%d h ago').format(Math.floor(sec / 3600));
}

function stateInfo(st) {
	st = st || {};
	switch (st.state) {
	case 'connected': return { label: _('Connected'), style: 'positive' };
	case 'connecting': return { label: _('Connecting…'), style: 'notice' };
	default: return { label: _('Disconnected'), style: 'negative' };
	}
}

// rpcError explains a failed call. Two failures are not about the tunnel at all, and the
// pages used to report them as "daemon not running":
//   - "Permission denied": rpcd reads its ACL files only when it starts, so an app that was
//     installed without its postinst (manual unpack) gets no permissions until rpcd reloads
//     (seen on a real OpenWrt 25.12 unit).
//   - the binary is missing: the client package is not installed.
function rpcError(err) {
	const msg = err && err.message ? err.message : String(err || '');
	if (/permission denied/i.test(msg))
		return _('LuCI exec permission is not in effect (Permission denied): after installing or upgrading the app, reload rpcd (/etc/init.d/rpcd restart) and sign in to LuCI again.');
	if (/not found|no such file/i.test(msg))
		return _('Client program not found: install tailcoop and luci-app-tailcoop, then start the service (/etc/init.d/tailcoop start).');
	return msg || _('Unknown error');
}

// PLAN maps planId to its display name. The pages fill it once the `pay` call delivered the
// catalogue; a plan that is not on record is the free tier in practice.
const PLAN = {};

function planName(id) {
	return PLAN[id] || (id == 'free' ? _('Free tier') : id || '—');
}

// planLine is the "current plan" text: name, and for a paid plan the validity date.
function planLine(st) {
	st = st || {};
	const id = st.planId || 'free';
	if (id == 'free')
		return planName(id) + ' · ' + _('small data allowance, upgrade by purchasing or redeeming an activation code');
	const until = String(st.planUntil || '').slice(0, 10);
	return planName(id) + (until ? ' · ' + _('Valid until ') + until : '');
}

function payMethods(t) {
	const names = { alipay: _('Alipay'), wechat: _('WeChat Pay'), paypal: 'PayPal', usdt: 'USDT-TRC20', usdt_eth: 'USDT-ERC20' };
	const l = ((t && t.methods) || []).map(function(m) { return names[m] || m; });
	return l.length ? _('Payment methods: ') + l.join(' / ') : '';
}

return baseclass.extend({
	rpc: rpc,
	fmtBytes: fmtBytes,
	fmtAgo: fmtAgo,
	stateInfo: stateInfo,
	rpcError: rpcError,
	PLAN: PLAN,
	planName: planName,
	planLine: planLine,
	payMethods: payMethods
});
