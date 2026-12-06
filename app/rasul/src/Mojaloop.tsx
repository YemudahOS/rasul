import { useEffect, useState } from 'react'
import { api } from './api'
import './Mojaloop.css'

type Container = {
  name: string
  resources: { requests?: Record<string, string> }
}

type PlannedObject = {
  apiVersion: string
  kind: string
  metadata: { name: string; namespace?: string }
  hook?: string
  workload?: { replicas?: number; containers: Container[]; initContainers?: Container[] }
  claims?: { name: string; storage: string; storageClass?: string }[]
}

type View = {
  context: string
  namespace: string
  chartVersion: string
  plans?: { release: string; objects: PlannedObject[]; images: string[] }[]
  changes?: { release: string; added: string[]; removed: string[] }[]
  observations?: string
  error?: string
}

type DeploymentRun = {
  context: string
  namespace: string
  status: '' | 'running' | 'failed' | 'succeeded'
  stage: string
  error?: string
}

type Deployment = { enabled: boolean; context?: string; deploymentUrl?: string; run: DeploymentRun }

function requests(object: PlannedObject) {
  if (!object.workload) return '—'
  const { containers, initContainers = [], replicas } = object.workload
  const format = (container: Container, label: string) => {
    const quantities = Object.entries(container.resources.requests ?? {})
    return <div key={label + container.name}>{label}{container.name} · {quantities.length
      ? quantities.map(([key, value]) => `${key} ${value}`).join(', ')
      : 'No requests declared'}</div>
  }
  return <>
    {replicas !== undefined && <div>{replicas} replicas</div>}
    {containers.map(container => format(container, ''))}
    {initContainers.map(container => format(container, 'Init · '))}
  </>
}

export function Mojaloop() {
  const [view, setView] = useState<View>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [deployment, setDeployment] = useState<Deployment>()
  const [namespace, setNamespace] = useState('mojaloop-sandbox')
  const [starting, setStarting] = useState(false)
  const [deploymentError, setDeploymentError] = useState('')
  const running = deployment?.run.status === 'running'
  const shouldPoll = deployment === undefined || running

  useEffect(() => {
    if (!shouldPoll) return
    const controller = new AbortController()
    let timer: ReturnType<typeof setTimeout>
    async function refresh() {
      try {
        const result: Deployment = await (await api('mojaloop/deploy', { signal: controller.signal })).json()
        if (controller.signal.aborted) return
        setDeployment(result)
        setDeploymentError('')
        if (result.run.status === 'running') timer = setTimeout(() => void refresh(), 2500)
      } catch (error) {
        if (!controller.signal.aborted) {
          setDeploymentError(error instanceof Error ? error.message : 'Could not read deployment progress.')
          if (running) timer = setTimeout(() => void refresh(), 5000)
        }
      }
    }
    void refresh()
    return () => {
      controller.abort()
      clearTimeout(timer)
    }
  }, [shouldPoll, running])

  async function deploy(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!deployment?.enabled || !deployment.context || running || starting) return
    if (!window.confirm(`Deploy Mojaloop 17.2.0 to ${deployment.context}/${namespace}? Rasul will install the backend and switch and run the sandbox tests.`)) return
    setStarting(true)
    setDeploymentError('')
    try {
      const run: DeploymentRun = await (await api('mojaloop/deploy', {
        method: 'POST',
        body: JSON.stringify({ context: deployment.context, namespace }),
      })).json()
      setDeployment({ ...deployment, run })
    } catch (error) {
      setDeploymentError(error instanceof Error ? error.message : 'Could not start the deployment.')
    } finally {
      setStarting(false)
    }
  }

  async function load(action: 'plan' | 'diff' | 'check' | 'images' | 'status', latest = false) {
    setBusy(true)
    setView(undefined)
    setError('')
    try {
      const result: View = await (await api(`mojaloop/${action}${latest ? '?deployment=latest' : ''}`)).json()
      setView(result)
    } catch (error) {
      setError(error instanceof Error ? error.message : 'Could not load Mojaloop data.')
    } finally {
      setBusy(false)
    }
  }

  return <section className="panel">
    <div className="panel-heading">
      <div>
        <h2>Deploy Mojaloop</h2>
        {view && <p>{view.context} / {view.namespace} · Chart {view.chartVersion}</p>}
      </div>
    </div>
    {deployment?.enabled && <form className="logs-toolbar" onSubmit={event => void deploy(event)}>
      <div><strong>Kubernetes context</strong><p>{deployment.context}</p></div>
      <label>New namespace
        <input value={namespace} onChange={event => setNamespace(event.target.value)} required maxLength={63}
          pattern="[a-z0-9](?:[a-z0-9\x2d]{0,61}[a-z0-9])?" disabled={running || starting} />
      </label>
      <button className="button primary" disabled={running || starting} type="submit">
        {starting ? 'Starting…' : 'Deploy sandbox'}
      </button>
    </form>}
    {deployment && !deployment.enabled && <div className="logs-toolbar">
      {deployment.deploymentUrl
        ? <a className="button primary" href={deployment.deploymentUrl}>Deploy sandbox</a>
        : <p>Open a deployment-enabled control server to install a sandbox.</p>}
    </div>}
    {deploymentError && <p className="error" role="alert">{deploymentError}</p>}
    {deployment?.run.status && <div className="mojaloop-plan">
      <p role="status"><strong>{deployment.run.context} / {deployment.run.namespace}</strong> · {deployment.run.status} · {deployment.run.stage}</p>
      {deployment.run.error && <p className="error" role="alert">{deployment.run.error}</p>}
      <button className="button secondary" disabled={busy} onClick={() => void load('status', true)}>View deployment releases</button>
    </div>}
    <div className="logs-toolbar">
      <button className="button secondary" disabled={busy} onClick={() => void load('plan')}>Preview charts</button>
      <button className="button secondary" disabled={busy} onClick={() => void load('diff')}>Compare release resources</button>
      <button className="button secondary" disabled={busy} onClick={() => void load('check')}>Check cluster</button>
      <button className="button secondary" disabled={busy} onClick={() => void load('images')}>Check image manifests</button>
      <button className="button secondary" disabled={busy} onClick={() => void load('status')}>Release status</button>
    </div>
    {busy && <p className="panel-footer" role="status">Collecting sandbox information…</p>}
    {(error || view?.error) && <p className="error" role="alert">{error || view?.error}</p>}
    {view?.observations && <div className="log-window"><pre>{view.observations}</pre></div>}
    {view?.changes?.map(change => <details key={change.release} className="mojaloop-plan" open>
      <summary>{change.release} · {change.added.length} added · {change.removed.length} removed</summary>
      <p>Resource identities compared with Helm’s recorded manifests and hooks.</p>
      {change.added.length > 0 && <ul>{change.added.map(item => <li key={item}>Added · {item}</li>)}</ul>}
      {change.removed.length > 0 && <ul>{change.removed.map(item => <li key={item}>Removed · {item}</li>)}</ul>}
    </details>)}
    {view?.plans?.map(plan => <details key={plan.release} className="mojaloop-plan">
      <summary>{plan.release} · {plan.objects.length} resources · {plan.images.length} images</summary>
      <ul>{plan.images.map(image => <li key={image}><code>{image}</code></li>)}</ul>
      <div className="table-wrap"><table>
        <thead><tr><th>Resource</th><th>Hook</th><th>Requests per pod</th><th>Storage claims</th></tr></thead>
        <tbody>{plan.objects.map(object => <tr key={`${object.apiVersion}/${object.kind}/${object.metadata.namespace ?? view.namespace}/${object.metadata.name}/${object.hook ?? ''}`}>
          <td>{object.kind} <code>{object.metadata.name}</code></td>
          <td>{object.hook ?? '—'}</td>
          <td>{requests(object)}</td>
          <td>{object.claims?.map(claim => <div key={claim.name}>{claim.name} · {claim.storage} · {claim.storageClass === '' ? 'No class' : claim.storageClass ?? 'Default class'}</div>) ?? '—'}</td>
        </tr>)}</tbody>
      </table></div>
    </details>)}
  </section>
}
