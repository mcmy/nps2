import { ArrowRight, Fingerprint, KeyRound, LoaderCircle, Plus, RefreshCw, ShieldCheck, Trash2 } from 'lucide-react';
import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { keyRequest, useKey, keyError, keyAvailable } from '../lib/passkey';
import { useI18n } from '../lib/i18n';
import { ConfirmDialog } from './Overlay';

type Key = { id: string; name: string; created_at: string };
export default function SecurityKeys({ notify }: { notify: (message: string, type?: 'success' | 'error') => void }) {
  const { t, language } = useI18n();
  const [items, setItems] = useState<Key[]>([]);
  const [name, setName] = useState('');
  const [busy, setBusy] = useState(false);
  const [loading, setLoading] = useState(true);
  const [removing, setRemoving] = useState<Key | null>(null);
  const available = keyAvailable();
  const load = useCallback(async () => {
    setLoading(true);
    try { const result = await keyRequest('list'); setItems(result.items); }
    catch (error) { notify(t(keyError(error)), 'error'); }
    finally { setLoading(false); }
  }, [notify, t]);
  useEffect(() => { if (available) void load(); else setLoading(false); }, [available, load]);
  async function bind(event: FormEvent) {
    event.preventDefault(); setBusy(true);
    try { await useKey(true, name); setName(''); notify(t('安全密钥已绑定')); await load(); }
    catch (error) { notify(t(keyError(error)), 'error'); }
    finally { setBusy(false); }
  }
  return <div className="page-enter security-page">
    <header className="page-header"><div><h1>{t('安全密钥')}</h1><p>{t('绑定后可直接登录，无需输入账号、密码和验证码。')}</p></div></header>
    <div className="security-layout">
      <section className="panel security-bind" aria-labelledby="bind-title">
        <div className="security-bind-intro"><span className="security-symbol"><KeyRound size={25} /></span><div><h2 id="bind-title">{t('绑定安全密钥')}</h2><p>{t('为当前账号添加便捷、安全的登录方式。')}</p></div></div>
        <form onSubmit={bind} className="security-bind-form">
          <div className="field"><label htmlFor="key-name">{t('密钥名称')}<span className="security-optional">{t('选填')}</span></label><input id="key-name" maxLength={40} value={name} onChange={e => setName(e.target.value)} placeholder={t('例如：日常使用的安全密钥')} /><small>{t('起一个容易识别的名称，方便管理多个密钥。')}</small></div>
          <div className="security-bind-actions"><button type="submit" className="btn primary" disabled={busy || !available}>{busy ? <LoaderCircle className="security-spinner" /> : <Plus />}{t(busy ? '处理中…' : '绑定安全密钥')}{!busy && <ArrowRight />}</button></div>
        </form>
        <div className="security-note"><Fingerprint size={20} /><p>{t('密钥须支持可发现凭据和用户验证，使用时可能需要 PIN、指纹或面容验证。')}</p></div>
        {!available && <div className="security-unavailable" role="alert">{t('安全密钥需要 HTTPS 或 localhost 及支持 WebAuthn 的浏览器')}</div>}
      </section>
      <aside className="panel security-guide" aria-labelledby="guide-title"><span className="security-guide-icon"><ShieldCheck size={22} /></span><h2 id="guide-title">{t('一次绑定，轻松登录')}</h2><p>{t('私钥由你的设备保管，登录时只需按提示验证身份。')}</p><ol>{['为密钥添加一个名称', '按浏览器提示完成绑定', '下次选择安全密钥登录'].map((step, index) => <li key={step}><span>{index + 1}</span>{t(step)}</li>)}</ol></aside>
    </div>
    <section className="panel security-list" aria-labelledby="keys-title">
      <header className="security-list-head"><div><h2 id="keys-title">{t('已绑定的密钥')}<span className="security-count">{items.length}</span></h2><p>{t('管理当前账号在此站点使用的安全密钥。')}</p></div><button type="button" className="btn" disabled={loading || busy || !available} onClick={() => void load()}><RefreshCw className={loading ? 'security-spinner' : ''} />{t('刷新')}</button></header>
      {loading ? <div className="security-empty" role="status"><LoaderCircle className="security-spinner" /><p>{t('正在加载安全密钥…')}</p></div> : items.length ? <ul className="security-key-list">{items.map(key => <li className="security-key-row" key={key.id}><span className="security-key-icon"><KeyRound size={21} /></span><div className="security-key-info"><strong>{key.name}</strong><span>{t('绑定时间')} · {new Date(key.created_at).toLocaleString(language === 'zh' ? 'zh-CN' : 'en-US')}</span></div><button type="button" className="btn danger security-remove" disabled={busy} aria-label={`${t('移除密钥')} ${key.name}`} onClick={() => setRemoving(key)}><Trash2 />{t('移除密钥')}</button></li>)}</ul> : <div className="security-empty"><span className="security-empty-icon"><KeyRound size={28} /></span><h3>{t('尚未绑定安全密钥')}</h3><p>{t('添加第一个安全密钥，下次登录更便捷。')}</p></div>}
    </section>
    {removing && <ConfirmDialog title={t('移除密钥')} message={`${removing.name}：${t('移除后，此密钥将无法登录当前账号。')}`} danger busy={busy} onCancel={() => setRemoving(null)} onConfirm={async () => { setBusy(true); try { await keyRequest('delete', { id: removing.id }); setRemoving(null); notify(t('安全密钥已移除')); await load(); } catch (error) { notify(t(keyError(error)), 'error'); } finally { setBusy(false); } }} />}
  </div>;
}
