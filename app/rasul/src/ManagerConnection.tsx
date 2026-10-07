import { useEffect, useState } from 'react'
import { Network, ShieldCheck } from 'lucide-react'
import { api } from './api'

type Connection = { host:string; username:string; port:number; has_credentials:boolean }
export function ManagerConnection({onConnected}:{onConnected:()=>void}) {
 const [settings,setSettings]=useState<Connection>({host:'',username:'root',port:22,has_credentials:false})
 const [password,setPassword]=useState(''),[busy,setBusy]=useState(''),[message,setMessage]=useState(''),[error,setError]=useState(''),[loading,setLoading]=useState(true)
 useEffect(()=>{let cancelled=false;api('manager').then(r=>r.json()).then((value:Connection)=>{if(!cancelled)setSettings(value)}).catch((e:Error)=>{if(!cancelled)setError(e.message)}).finally(()=>{if(!cancelled)setLoading(false)});return()=>{cancelled=true}},[])
 async function submit(action:'test'|'connect') {
  setBusy(action);setError('');setMessage('')
  try {
   await api(`manager/${action}`,{method:'POST',body:JSON.stringify({...settings,password})})
   setMessage(action==='test'?'Connection verified. Docker Swarm manager is ready.':'Manager connected. Your settings are saved and active.')
   if(action==='connect'){setPassword('');setSettings({...settings,has_credentials:true});onConnected()}
  }catch(e){setError((e as Error).message)}finally{setBusy('')}
 }
 const disabled=loading||!!busy
 return <section className="panel manager-connection"><div className="panel-heading"><div><h2><Network size={18}/> Manager connection</h2><p>Connect your Swarm manager using its SSH account.</p></div><ShieldCheck size={22}/></div><form onSubmit={e=>{e.preventDefault();void submit('connect')}} className="manager-form">
 <div className="manager-address"><label>Manager hostname or IP<input disabled={disabled} required placeholder="165.22.124.181" value={settings.host} onChange={e=>setSettings({...settings,host:e.target.value})}/></label><label>SSH username<input disabled={disabled} required autoComplete="off" placeholder="root" value={settings.username} onChange={e=>setSettings({...settings,username:e.target.value})}/></label><label>SSH port<input disabled={disabled} required type="number" min={1} max={65535} value={settings.port} onChange={e=>setSettings({...settings,port:Number(e.target.value)})}/></label></div>
 <label>SSH password<span>{settings.has_credentials?'Leave blank to keep saved authentication':'Password for your SSH account on the manager'}</span><input disabled={disabled} type="password" autoComplete="new-password" required={!settings.has_credentials} placeholder={settings.has_credentials?'Saved authentication available':'Enter the manager SSH password'} value={password} onChange={e=>setPassword(e.target.value)}/></label>
 <p className="muted">Rasul remembers the server identity on first connection and rejects later changes. Your manager must allow SSH password login. Submit your password over HTTPS or a localhost SSH forward.</p>
 {error&&<div className="error" role="alert">{error}</div>}{message&&<div className="notice" role="status">{message}</div>}
 <div className="manager-actions"><button type="button" className="button secondary" disabled={disabled||(!settings.has_credentials&&!password)} onClick={()=>void submit('test')}>{busy==='test'?'Testing…':'Test connection'}</button><button className="button primary" disabled={disabled||(!settings.has_credentials&&!password)}>{busy==='connect'?'Connecting…':'Save and connect'}</button></div>
 </form></section>
}
