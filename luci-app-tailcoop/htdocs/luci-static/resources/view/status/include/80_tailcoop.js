'use strict';
'require baseclass';
'require tailcoop';

// Overview 页挂件（LuCI 自动加载 view/status/include/*.js）：一行状态 + 出口区域 + 当前套餐。

const T = L.tailcoop;

return baseclass.extend({
	title: 'TailCoop VPN',

	load: function() {
		// The catalogue is what turns a planId into a name. Without it (logged out, offline)
		// the id is shown as is.
		return Promise.all([
			T.rpc('status').catch(function(err) { return { error: err }; }),
			T.rpc('pay', {}).catch(function() { return {}; })
		]).then(function(r) {
			(r[1].plans || []).forEach(function(p) { T.PLAN[p.planId] = p.name; });
			return r[0];
		});
	},

	render: function(st) {
		if (!st || st.error) {
			const msg = st && st.error ? T.rpcError(st.error) : '';
			// A permission problem is not an unreachable daemon: say what has to be done.
			const head = /permission denied/i.test(String(st && st.error && st.error.message || '')) ? '' : _('Daemon unreachable: ');
			return E('div', { 'class': 'cbi-section-descr' }, head + msg);
		}
		const si = T.stateInfo(st.tunnel);
		const t = st.tunnel || {};
		return E('table', { 'class': 'table' }, [
			E('tr', { 'class': 'tr' }, [
				E('td', { 'class': 'td left', 'width': '33%' }, _('Status')),
				E('td', { 'class': 'td left' }, E('span', { 'class': 'label ' + si.style }, si.label))
			]),
			E('tr', { 'class': 'tr' }, [
				E('td', { 'class': 'td left' }, _('Exit')),
				E('td', { 'class': 'td left' }, t.state === 'stopped' ? (st.loggedIn ? '-' : _('Not logged in')) : (t.region || st.regionLabel || '-'))
			]),
			E('tr', { 'class': 'tr' }, [
				E('td', { 'class': 'td left' }, _('Current plan')),
				E('td', { 'class': 'td left' }, st.loggedIn ? T.planLine(st) : '-')
			]),
			E('tr', { 'class': 'tr' }, [
				E('td', { 'class': 'td left' }, _('Traffic')),
				E('td', { 'class': 'td left' }, t.state === 'stopped' ? '-' : '↓ ' + T.fmtBytes(t.rxBytes) + '  ↑ ' + T.fmtBytes(t.txBytes) + ' · ' + _('Handshake %s').format(T.fmtAgo(t.handshakeAgeSec)))
			]),
			E('tr', { 'class': 'tr' }, [
				E('td', { 'class': 'td left' }, _('Auto-connect')),
				E('td', { 'class': 'td left' }, st.loggedIn ? (st.enabled ? _('On') : _('Off')) : '-')
			])
		]);
	}
});
