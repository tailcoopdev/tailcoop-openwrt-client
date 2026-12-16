'use strict';
'require dom';
'require fs';
'require ui';
'require view';
'require tailcoop';

// TailCoop 主页面：登录（邮箱验证码 / 母鸡账号设备码 / 令牌）、连接开关、出口区域、
// 流量、激活码兑换、诊断与日志。所有操作走 /usr/bin/tailcoop rpc（见 tailcoop.js）。
// 状态轮询：连接中 3s，已连接 10s，停止/未登录不轮询。
//
// 国际化：界面文字的源串是英文，由 LuCI 的 _() 按当前语言翻译；译文在 po/<语言>/tailcoop.po，
// mkpkg i18n 把它编译成 /usr/lib/lua/luci/i18n/tailcoop.<语言>.lmo，打成语言包
// luci-i18n-tailcoop-<语言>（应用包本身不带译文：英文界面不需要语言包）。改 _() 里的英文串时
// 同步改 po（go test ./mkpkg 核对两边一致）。同一中文词在不同位置译法不同时（「连接」既是
// 卡片 Connection 也是按钮 Connect），以英文串区分。

const T = L.tailcoop;

function card(title) {
	const fs_ = E('fieldset', { 'class': 'cbi-section' }, E('legend', {}, title));
	return fs_;
}

function row(label, node) {
	return E('div', { 'class': 'cbi-value' }, [
		E('div', { 'class': 'cbi-value-title', 'style': 'width:180px' }, label),
		E('div', { 'class': 'cbi-value-field', 'style': 'display:flex;flex-wrap:wrap;gap:6px;align-items:center' }, node)
	]);
}

function btn(label, style, handler, disabled) {
	return E('button', {
		'class': 'cbi-button cbi-button-' + style,
		'click': handler,
		'disabled': disabled ? '' : null
	}, label);
}

function input(placeholder, type, value) {
	return E('input', { 'type': type || 'text', 'class': 'cbi-input-text', 'placeholder': placeholder, 'value': value || '', 'style': 'min-width:240px' });
}

// safeURL: a link is opened only for an http(s) URL (or a protocol-relative one) that the account
// service sent. Anything else - javascript:, data:, a value with control characters or
// whitespace around it, one with a user:password@ host - is shown as text. Such a value in an
// href runs script in the admin's LuCI session when clicked, and rpcd is root behind it. The
// client's rpc refuses these values before they leave the daemon (safeURL in rpc.go); this is
// the same rule on the page, so a stale page or another source cannot undo it.
function safeURL(url) {
	if (typeof url != 'string' || url == '' || /[\x00-\x20\x7f]/.test(url))
		return '';
	if (!/^(https?:\/\/|\/\/)[^\s\/?#]+/i.test(url))
		return '';
	if (/^(?:https?:)?\/\/[^\/?#]*@/i.test(url))
		return '';
	return url;
}

// link is the only place a URL from the status becomes an anchor; a refused one stays text
// (with its value, so the admin sees what the service sent).
function link(url, label) {
	if (!safeURL(url))
		return E('span', {}, label ? [ label, ' (', url, ')' ] : url);
	return E('a', { 'href': url, 'target': '_blank', 'rel': 'noopener noreferrer' }, label || url);
}

function errorBox(err) {
	return E('div', { 'class': 'alert-message warning', 'style': 'margin-top:8px' }, [ _('Error: '), err && err.message ? err.message : String(err) ]);
}

// clear empties an element. Always use this (or replace the node): `el.nodeValue = ''` does
// nothing on an element (nodeValue is null there), so a refresh that "clears" that way
// appends instead, and status lines, buttons and spinners pile up on every poll.
function clear(node) {
	while (node.firstChild)
		node.removeChild(node.firstChild);
}

function copyText(text) {
	if (navigator.clipboard && navigator.clipboard.writeText)
		return navigator.clipboard.writeText(text).catch(function() { legacyCopy(text); });
	legacyCopy(text);
	return Promise.resolve();
}

function legacyCopy(text) {
	const ta = E('textarea', { 'style': 'position:fixed;left:-9999px' }, text);
	document.body.appendChild(ta);
	ta.select();
	try { document.execCommand('copy'); } catch (e) {}
	document.body.removeChild(ta);
}

return view.extend({
	load: function() {
		return T.rpc('status').catch(function(err) { return { ok: false, error: err.message }; });
	},

	render: function(status) {
		const page = E('div');
		this._timer = null;
		this._mount(page, status || {});
		return page;
	},

	// mount 绘制整页并启动轮询；操作完成后用新的 status 重新 mount。
	_mount: function(page, st) {
		const self = this;
		clear(page);

		if (st.error) {
			// Every card goes through the same rpc: nothing else on the page can work. Say why
			// (a permission problem is not a daemon that is down) and offer a retry.
			page.appendChild(E('div', { 'class': 'alert-message warning' }, [
				_('Cannot read the status: '), T.rpcError(st.error), ' ',
				btn(_('Retry'), 'light', function() {
					T.rpc('status').then(function(s) { self._mount(page, s); }).catch(function(e) { self._mount(page, { error: e }); });
				})
			]));
			return;
		}
		if (!st.daemonUp) {
			page.appendChild(E('div', { 'class': 'alert-message warning' }, [
				_('The tunnel daemon is not running: '), E('code', {}, '/etc/init.d/tailcoop start'),
				_('(start the service the first time after installing)')
			]));
		}

		// ---- 连接状态卡 ----
		const statusCard = card(_('Connection'));
		const statusLine = E('div', { 'style': 'font-size:1.3em;margin:6px 0' });
		const detailLine = E('div', { 'class': 'cbi-section-descr' });
		const errLine = E('div');
		const ctl = E('div', { 'style': 'display:flex;gap:8px;flex-wrap:wrap;align-items:center;margin-top:8px' });
		statusCard.appendChild(statusLine);
		statusCard.appendChild(detailLine);
		statusCard.appendChild(errLine);
		statusCard.appendChild(ctl);
		page.appendChild(statusCard);
		this._fillStatus(statusLine, detailLine, errLine, ctl, st);

		if (!st.loggedIn) {
			page.appendChild(this._loginCard(st));
		}
		else {
			page.appendChild(this._usageCard(st));
			page.appendChild(this._redeemCard(st));
			const acct = card(_('Account'));
			acct.appendChild(row(_('Account'), E('span', {}, st.label || '-')));
			acct.appendChild(row(_('Device'), E('span', {}, (st.deviceName || '-') + ' (' + (st.deviceId || '-') + ')')));
			acct.appendChild(row('', btn(_('Log out'), 'reset', function() {
				if (!window.confirm(_('Log out? The device credentials are erased and the tunnel is disconnected.')))
					return;
				T.rpc('logout', {}).then(function(s) { self._mount(page, s); }).catch(function(e) { ui.addNotification(_('Log out failed'), E('p', {}, e.message), 'error'); });
			})));
			page.appendChild(acct);
		}

		page.appendChild(this._diagCard());
		this._schedule(statusLine, detailLine, errLine, ctl, page, st);
	},

	_fillStatus: function(statusLine, detailLine, errLine, ctl, st) {
		const self = this;
		const t = st.tunnel || { state: 'stopped' };
		const si = T.stateInfo(t);
		clear(statusLine);
		statusLine.appendChild(E('span', { 'class': 'label ' + si.style, 'style': 'font-size:1em;padding:4px 10px' }, si.label));
		if (t.state != 'stopped')
			statusLine.appendChild(E('span', { 'style': 'margin-left:10px' }, t.region || st.regionLabel || ''));
		clear(detailLine);
		const parts = [];
		if (t.state == 'connected') {
			parts.push(_('Handshake %s').format(T.fmtAgo(t.handshakeAgeSec)));
			parts.push('↓ ' + T.fmtBytes(t.rxBytes) + '  ↑ ' + T.fmtBytes(t.txBytes));
			if (t.candidate)
				parts.push(_('Endpoint ') + t.candidate);
			parts.push(_('Obfuscation: ') + (t.obfs ? _('On') : _('Off')));
			if (t.since)
				parts.push(_('Since ') + t.since.replace('T', ' ').slice(0, 19) + ' UTC');
		}
		else if (t.state == 'connecting')
			parts.push(_('Waiting for the first handshake…'));
		if (st.loggedIn)
			parts.push(_('Auto-connect: ') + (st.enabled ? _('On') : _('Off')));
		detailLine.appendChild(document.createTextNode(parts.join(' · ')));
		clear(errLine);
		if (t.lastError)
			errLine.appendChild(E('div', { 'class': 'alert-message warning', 'style': 'margin-top:6px' }, _('Last error: ') + t.lastError));

		clear(ctl);
		if (!st.loggedIn)
			return;
		const connected = t.state == 'connected';
		const connecting = t.state == 'connecting';
		ctl.appendChild(btn(connecting ? _('Connecting…') : connected ? _('Disconnect') : _('Connect'), connected ? 'reset' : 'apply', function() {
			ctl.querySelectorAll('button').forEach(function(b) { b.disabled = true; });
			const busy = ui.showModal(connected ? _('Disconnect') : _('Connect'), E('p', { 'class': 'spinning' }, _('Please wait…')));
			T.rpc(connected ? 'down' : 'up', {}).then(function(s) {
				ui.hideModal();
				self._mount(self._lastPage, s);
			}).catch(function(e) {
				ui.hideModal();
				ui.addNotification(connected ? _('Disconnect failed') : _('Connect failed'), E('p', {}, e.message), 'error');
				T.rpc('status').then(function(s) { self._mount(self._lastPage, s); }).catch(function() {});
			});
		}, connecting));
		if (st.regions && st.regions.length > 1) {
			const sel = E('select', { 'class': 'cbi-input-select', 'style': 'min-width:160px' });
			st.regions.forEach(function(r) {
				sel.appendChild(E('option', { 'value': r.code, 'selected': r.current ? '' : null }, (r.label || r.code) + ' (' + r.code + ')'));
			});
			ctl.appendChild(sel);
			ctl.appendChild(btn(_('Switch exit'), 'apply', function() {
				const code = sel.value;
				if (st.regionCode == code)
					return;
				ui.showModal(_('Switch exit'), E('p', { 'class': 'spinning' }, _('Reconnecting to %s…').format(code)));
				T.rpc('region', { code: code }).then(function(s) {
					ui.hideModal();
					self._mount(self._lastPage, s);
				}).catch(function(e) {
					ui.hideModal();
					ui.addNotification(_('Switch failed'), E('p', {}, e.message), 'error');
				});
			}));
		}
	},

	_schedule: function(statusLine, detailLine, errLine, ctl, page, st) {
		const self = this;
		if (this._timer) {
			window.clearTimeout(this._timer);
			this._timer = null;
		}
		this._lastPage = page;
		const t = st.tunnel || {};
		let ms = 0;
		// The tunnel should be up but is not yet (a region switch rebuilds it, a retry is due):
		// keep polling, or the page would freeze on "Disconnected" while the daemon reconnects.
		if (st.loggedIn && (t.state == 'connecting' || (t.state == 'stopped' && st.enabled)))
			ms = 3000;
		else if (t.state == 'connected')
			ms = 10000;
		if (!ms)
			return;
		this._timer = window.setTimeout(function() {
			T.rpc('status').then(function(s) {
				if (self._lastPage !== page)
					return;
				// Connected/disconnected transition: rebuild the page so dependent cards appear.
				const was = (st.tunnel || {}).state, now = (s.tunnel || {}).state;
				if ((was == 'connecting' && now != 'connecting') || (s.loggedIn != st.loggedIn))
					return self._mount(page, s);
				self._fillStatus(statusLine, detailLine, errLine, ctl, s);
				st.tunnel = s.tunnel;
				return self._schedule(statusLine, detailLine, errLine, ctl, page, s);
			}).catch(function() {
				return self._schedule(statusLine, detailLine, errLine, ctl, page, st);
			});
		}, ms);
	},

	// ---- 登录卡 ----
	_loginCard: function(st) {
		const self = this;
		const c = card(_('Sign in to TailCoop'));
		const body = E('div');
		const tabs = E('div', { 'class': 'cbi-tabmenu', 'style': 'margin-bottom:8px' });
		const modes = [ [ 'email', _('Email code') ], [ 'device', _('Account device code') ], [ 'token', _('Token') ] ];
		const terms = E('input', { 'type': 'checkbox', 'checked': 'checked' });
		// The legal links are single children of the row, next to their separators. An array
		// nested in the children of E() is taken for one text: until 0.1.2 the row read
		// "https://<service>/pay/terms , / ,https://<service>/pay/privacy , / , ...".
		const legal = [];
		(st.legal || []).forEach(function(l, i) { if (i) legal.push(' / '); legal.push(link(l.url, l.label)); });
		const legalRow = E('div', { 'style': 'margin-top:10px' }, [
			terms, ' ',
			E('label', {}, _('I have read and agree to')),
			' '
		].concat(legal));
		function accepted() { return terms.checked; }
		function termsErr() { return accepted() ? null : errorBox(_('Please tick the box to accept the terms of service')); }

		modes.forEach(function(m) {
			tabs.appendChild(E('div', { 'class': 'cbi-tab', 'data-mode': m[0], 'click': function(ev) {
				tabs.querySelectorAll('div').forEach(function(d) { d.className = 'cbi-tab'; });
				ev.currentTarget.className = 'cbi-tab cbi-tab-active';
				draw(m[0]);
			} }, m[1]));
		});
		c.appendChild(tabs);
		c.appendChild(body);
		c.appendChild(legalRow);

		function draw(mode) {
			clear(body);
			body.appendChild(E('div', { 'class': 'cbi-section-descr', 'style': 'margin-bottom:8px' },
				mode == 'email' ? _('Enter your email address to receive a 6-digit code (valid for 10 minutes). New addresses are registered on first sign-in.') :
				mode == 'device' ? _('Open the link in a browser on any device, sign in with your account, then come back to this page.') :
				_('Fallback: paste an account token (g_…) and an order number to activate.')));
			const err = E('div');
			if (mode == 'email') {
				const email = input(_('Email address'), 'email');
				const code = input(_('6-digit code'), 'text');
				code.style.minWidth = '140px';
				let sentTo = null;
				const send = btn(_('Send code'), 'apply', function() {
					clear(err);
					const e = termsErr(); if (e) { err.appendChild(e); return; }
					if (!email.value || email.value.indexOf('@') < 0) { err.appendChild(errorBox(_('Please enter an email address'))); return; }
					send.disabled = true;
					T.rpc('login-email-request', { email: email.value.trim(), acceptTerms: accepted() }).then(function(r) {
						sentTo = email.value.trim();
						code.parentNode.style.display = '';
						err.appendChild(E('div', { 'class': 'alert-message success' }, _('Code sent to %s, valid for %d minutes').format(sentTo, Math.round((r.expiresIn || 600) / 60))));
						let left = 60;
						send.textContent = _('Resend in %d s').format(left);
						const iv = window.setInterval(function() {
							left--;
							if (left <= 0) { window.clearInterval(iv); send.disabled = false; send.textContent = _('Send code'); }
							else send.textContent = _('Resend in %d s').format(left);
						}, 1000);
					}).catch(function(e) {
						send.disabled = false;
						err.appendChild(errorBox(e));
					});
				});
				const login = btn(_('Sign in and activate'), 'apply important', function() {
					clear(err);
					if (!sentTo) { err.appendChild(errorBox(_('Please request the code first'))); return; }
					if (!code.value || code.value.trim().length < 4) { err.appendChild(errorBox(_('Please enter the code from the email'))); return; }
					login.disabled = true;
					T.rpc('login-email-verify', { email: sentTo, code: code.value.trim(), acceptTerms: accepted() }).then(function(s) {
						ui.addNotification(_('Signed in'), E('p', {}, s.label || ''), 'info');
						self._mount(self._lastPage, s);
					}).catch(function(e) {
						login.disabled = false;
						err.appendChild(errorBox(e));
					});
				}, true);
				body.appendChild(row(_('Email'), [ email, send ]));
				const codeRow = row(_('Code'), [ code, login ]);
				codeRow.style.display = 'none';
				body.appendChild(codeRow);
			}
			else if (mode == 'device') {
				const info = E('div');
				const start = btn(_('Start sign-in'), 'apply', function() {
					clear(err);
					const e = termsErr(); if (e) { err.appendChild(e); return; }
					start.disabled = true;
					T.rpc('login-device-start', { acceptTerms: accepted() }).then(function(r) {
						clear(info);
						info.appendChild(row(_('Step 1'), link(r.verificationUrl, _('Open the sign-in page in a browser (or copy the link to your phone)'))));
						info.appendChild(row(_('Step 2'), [ _('Enter this code: '), E('strong', { 'style': 'font-size:1.4em;letter-spacing:2px' }, r.userCode), ' ',
							btn(_('Copy'), 'light', function() { copyText(r.userCode); }) ]));
						const status = row(_('Status'), E('span', { 'class': 'spinning' }, _('Waiting for the sign-in to complete…')));
						info.appendChild(status);
						const deadline = Date.now() + (r.expiresIn || 600) * 1000;
						const tick = function() {
							if (Date.now() > deadline) { status.lastChild.className = ''; status.lastChild.textContent = _('Timed out, please start again'); start.disabled = false; return; }
							T.rpc('login-device-poll', { deviceCode: r.deviceCode, acceptTerms: accepted() }).then(function(s) {
								if (s.pending) { window.setTimeout(tick, (r.interval || 5) * 1000); return; }
								ui.addNotification(_('Signed in'), E('p', {}, s.label || ''), 'info');
								self._mount(self._lastPage, s);
							}).catch(function(e) {
								status.lastChild.className = '';
								status.lastChild.textContent = e.message;
								start.disabled = false;
							});
						};
						window.setTimeout(tick, 1000);
					}).catch(function(e) {
						start.disabled = false;
						err.appendChild(errorBox(e));
					});
				});
				body.appendChild(row(_('Device code sign-in'), start));
				body.appendChild(info);
			}
			else {
				const token = input(_('g_… account token'), 'password');
				const order = input(_('Order number (leave empty for the free tier)'));
				order.style.minWidth = '180px';
				const go = btn(_('Activate'), 'apply', function() {
					clear(err);
					if (!token.value.trim()) { err.appendChild(errorBox(_('Please enter the token'))); return; }
					go.disabled = true;
					T.rpc('login-activate', { token: token.value.trim(), order: order.value.trim(), acceptTerms: accepted() }).then(function(s) {
						ui.addNotification(_('Activated'), E('p', {}, s.label || ''), 'info');
						self._mount(self._lastPage, s);
					}).catch(function(e) {
						go.disabled = false;
						err.appendChild(errorBox(e));
					});
				});
				body.appendChild(row(_('Token'), token));
				body.appendChild(row(_('Order'), [ order, go ]));
			}
			body.appendChild(err);
		}
		tabs.firstChild.className = 'cbi-tab cbi-tab-active';
		draw('email');
		return c;
	},

	// ---- 流量卡 ----
	_usageCard: function(st) {
		const c = card(_('Usage'));
		const body = E('div');
		const refresh = btn(_('Refresh'), 'light', function() { load(); });
		c.appendChild(row('', refresh));
		c.appendChild(body);
		function load() {
			clear(body);
			body.appendChild(E('p', { 'class': 'spinning' }, _('Loading…')));
			T.rpc('usage', { days: 7 }).then(function(u) {
				clear(body);
				const pct = u.quotaBytes > 0 ? Math.min(100, Math.floor(100 * u.usedBytes / u.quotaBytes)) : 0;
				body.appendChild(row(_('Plan'), E('span', {}, T.planName(u.planId))));
				body.appendChild(row(_('This period'), E('span', {}, T.fmtBytes(u.usedBytes) + (u.quotaBytes > 0 ? ' / ' + T.fmtBytes(u.quotaBytes) : ''))));
				if (u.quotaBytes > 0)
					body.appendChild(row('', E('div', { 'class': 'cbi-progressbar', 'title': pct + '%' }, E('div', { 'style': 'width:' + pct + '%' }))));
				if (u.cycleEnd)
					body.appendChild(row(_('Period ends'), E('span', {}, String(u.cycleEnd).replace('T', ' ').slice(0, 10))));
				if (u.devices && u.devices.length) {
					const tb = E('table', { 'class': 'table' });
					tb.appendChild(E('tr', { 'class': 'tr table-titles' }, [ E('th', { 'class': 'th' }, _('Device')), E('th', { 'class': 'th' }, '↓'), E('th', { 'class': 'th' }, '↑') ]));
					u.devices.forEach(function(d) {
						tb.appendChild(E('tr', { 'class': 'tr' }, [ E('td', { 'class': 'td' }, d.name), E('td', { 'class': 'td' }, T.fmtBytes(d.rxBytes)), E('td', { 'class': 'td' }, T.fmtBytes(d.txBytes)) ]));
					});
					body.appendChild(tb);
				}
				if (u.history && u.history.length) {
					const th = E('table', { 'class': 'table', 'style': 'margin-top:8px' });
					th.appendChild(E('tr', { 'class': 'tr table-titles' }, [ E('th', { 'class': 'th' }, _('Period')), E('th', { 'class': 'th' }, '↓'), E('th', { 'class': 'th' }, '↑'), E('th', { 'class': 'th' }, _('Total')) ]));
					u.history.slice(-7).forEach(function(h) {
						th.appendChild(E('tr', { 'class': 'tr' + (h.current ? ' cbi-row-active' : '') }, [ E('td', { 'class': 'td' }, h.label), E('td', { 'class': 'td' }, T.fmtBytes(h.rxBytes)), E('td', { 'class': 'td' }, T.fmtBytes(h.txBytes)), E('td', { 'class': 'td' }, T.fmtBytes(h.totalBytes)) ]));
					});
					body.appendChild(th);
				}
			}).catch(function(e) {
				clear(body);
				body.appendChild(errorBox(e));
			});
		}
		load();
		return c;
	},

	// ---- 套餐与激活码：当前套餐、目录、购买入口、兑换（与内置 Web 控制台同一套逻辑） ----
	_redeemCard: function(st) {
		const self = this;
		const c = card(_('Plans and activation codes'));
		const now = row(_('Current plan'), E('span', { 'class': 'spinning' }, _('Reading…')));
		c.appendChild(now);
		const cat = E('div');
		c.appendChild(row(_('Plan catalogue'), cat));
		const buy = E('div', { 'style': 'display:flex;flex-wrap:wrap;gap:8px;align-items:center' }, E('span', { 'class': 'spinning' }, _('Fetching purchase options…')));
		c.appendChild(row(_('Purchase'), buy));
		const guide = E('pre', { 'class': 'cbi-section', 'style': 'display:none;margin:6px 0 0;white-space:pre-wrap;font-size:12px' });
		c.appendChild(guide);
		const code = input(_('Activation code (sent after the Telegram purchase)'));
		const err = E('div');
		const go = btn(_('Redeem'), 'apply', function() {
			clear(err);
			if (!code.value.trim()) { err.appendChild(errorBox(_('Please enter the activation code'))); return; }
			go.disabled = true;
			T.rpc('redeem', { code: code.value.trim() }).then(function(r) {
				// The plan just changed. Keep the message for the rebuilt page, then refresh
				// everything that shows the plan (current plan, usage, exit list).
				// The warning from the backend follows a full stop: "。" in Chinese, ". " in English.
				self._flash = { style: r.warn ? 'warning' : 'success',
					text: _('Redeemed: %s (%d days)').format(T.planName(r.planId), r.durationDays) + (r.warn ? _('. ') + r.warn : '') };
				return T.rpc('status');
			}).then(function(s) {
				self._mount(self._lastPage, s);
			}).catch(function(e) {
				go.disabled = false;
				err.appendChild(errorBox(e));
			});
		});
		c.appendChild(row(_('Activation code'), [ code, go ]));
		c.appendChild(err);
		if (this._flash) {
			err.appendChild(E('div', { 'class': 'alert-message ' + this._flash.style }, this._flash.text));
			this._flash = null;
		}
		// The catalogue and the purchase link come from the account backend. When they cannot
		// be read the current plan (from the status) and the redeem box keep working.
		const drawPlan = function() {
			clear(now.children[1]);
			now.children[1].appendChild(E('span', {}, T.planLine(st)));
		};
		T.rpc('pay', {}).then(function(p) {
			(p.plans || []).forEach(function(pl) { T.PLAN[pl.planId] = pl.name; });
			drawPlan();
			clear(cat);
			if (p.plans && p.plans.length) {
				const tb = E('table', { 'class': 'table' });
				tb.appendChild(E('tr', { 'class': 'tr table-titles' }, [
					E('th', { 'class': 'th' }, _('Plan')), E('th', { 'class': 'th' }, _('Data / period')), E('th', { 'class': 'th' }, _('Price'))
				]));
				p.plans.forEach(function(pl) {
					tb.appendChild(E('tr', { 'class': 'tr' }, [
						E('td', { 'class': 'td left' }, E('strong', {}, pl.name || pl.planId)),
						E('td', { 'class': 'td left' }, (pl.quota || '') + (pl.period ? ' / ' + pl.period : '')),
						E('td', { 'class': 'td left' }, pl.price || '')
					]));
				});
				cat.appendChild(tb);
			}
			else
				cat.appendChild(E('span', { 'class': 'cbi-section-descr' }, p.plansError || _('No plans available to purchase')));
			clear(buy);
			if (p.buyUrl) {
				// Straight into the bot's order flow (or the group when no bot is configured).
				buy.appendChild(link(p.buyUrl, _('Buy on Telegram')));
				buy.appendChild(btn(_('Purchase steps'), 'light', function() { guide.style.display = guide.style.display == 'none' ? '' : 'none'; }));
			}
			else
				buy.appendChild(E('span', { 'class': 'cbi-section-descr' }, _('Online purchase is not open yet, please use an activation code.')));
			const methods = T.payMethods(p.telegram);
			if (methods)
				buy.appendChild(E('span', { 'class': 'cbi-section-descr' }, methods));
			guide.textContent = p.guide || '';
		}).catch(function(e) {
			drawPlan();
			clear(cat);
			cat.appendChild(E('span', { 'class': 'label warning' }, e.message));
			clear(buy);
			buy.appendChild(E('span', { 'class': 'label warning' }, e.message));
		});
		return c;
	},

	// ---- 诊断 ----
	_diagCard: function() {
		const c = card(_('Diagnostics'));
		const body = E('div');
		const run = function() {
			clear(body);
			body.appendChild(E('p', { 'class': 'spinning' }, _('Checking…')));
			// The daemon's recent happenings come worded in the page's language (rpc "events"); the
			// raw log under them is the daemon's own output, for support, folded away.
			Promise.all([
				T.rpc('doctor', {}).catch(function(e) { return { checks: [ { name: _('Self-test'), ok: false, detail: e.message } ] }; }),
				T.rpc('events', {}).catch(function(e) { return { error: e.message }; }),
				T.rpc('logs', { lines: 50 }).catch(function() { return { lines: [] }; })
			]).then(function(r) {
				clear(body);
				const tb = E('table', { 'class': 'table' });
				(r[0].checks || []).forEach(function(ch) {
					tb.appendChild(E('tr', { 'class': 'tr' }, [
						E('td', { 'class': 'td', 'style': 'width:40px' }, E('span', { 'class': 'label ' + (ch.ok ? 'positive' : 'warning') }, ch.ok ? _('OK') : _('Failed'))),
						E('td', { 'class': 'td left', 'style': 'width:180px' }, ch.name),
						E('td', { 'class': 'td left' }, ch.detail)
					]));
				});
				body.appendChild(tb);
				const two = function(n) { return (n < 10 ? '0' : '') + n; };
				const stamp = function(sec) {
					const d = new Date(sec * 1000);
					return two(d.getMonth() + 1) + '-' + two(d.getDate()) + ' ' + two(d.getHours()) + ':' + two(d.getMinutes());
				};
				// The texts are the daemon's, already in the page's language; they are only placed,
				// newest first, a thing that happened again counted on its line ("(x3)").
				const lines = (r[1].events || []).map(function(e) { return stamp(e.at) + '  ' + e.text + (e.again ? ' (x' + (e.again + 1) + ')' : ''); });
				body.appendChild(E('h3', {}, _('Recent events')));
				const list = E('pre', { 'class': 'cbi-section', 'style': 'max-height:260px;overflow:auto;font-size:12px' });
				// An error from the call is worded by rpcError (a missing exec grant says what to do).
				list.textContent = r[1].error ? T.rpcError(r[1].error) : (lines.join('\n') || _('(no events yet)'));
				body.appendChild(list);
				const pre = E('pre', { 'class': 'cbi-section', 'data-raw': 'log', 'style': 'max-height:260px;overflow:auto;font-size:12px;margin-top:6px' });
				pre.textContent = (r[2].lines || []).join('\n') || _('(no log entries yet)');
				body.appendChild(E('details', { 'style': 'margin-top:8px' }, [
					E('summary', { 'style': 'cursor:pointer' }, _('Raw log (daemon output, not translated)')),
					pre
				]));
			});
		};
		c.appendChild(row('', btn(_('Check again'), 'light', run)));
		c.appendChild(body);
		run();
		return c;
	}
});
