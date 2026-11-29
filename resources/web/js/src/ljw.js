import {matchesRendezvous, translate} from './common'
import {decodeBase64} from './crypto'

function stringToUint8Array(str) {
    var arr = [];
    for (var i = 0, j = str.length; i < j; ++i) {
        arr.push(str.charCodeAt(i));
    }

    var tmpUint8Array = new Uint8Array(arr);
    return tmpUint8Array
}

function getQueryVariable() {
    const query = window.location.hash.substring(3);
    const vars = query.split("&");
    for (var i = 0; i < vars.length; i++) {
        var pair = vars[i].split("=");
        window._gwen.kv[pair[0]] = pair[1]
    }
}

const launchParams = () => new URLSearchParams(window.location.hash.startsWith('#/?') ? window.location.hash.slice(3) : '')
const launch = launchParams()
export const sharedLaunch = launch.has('share_token')
export const managedLaunch = launch.get('managed') === '1' && !sharedLaunch
export const shareToken = launch.get('share_token')
const launchSession = launch.get('launch_session') || ''

export const ordinaryNetworkOptions = new Set(['custom-rendezvous-server', 'relay-server', 'key'])
const sharedAccountOptions = new Set(['access_token', 'access_token_deployment', 'user_info'])

export function clearWebClientAccount() {
    for (const key of ['access_token', 'access_token_deployment', 'user_info', 'account-id-server', 'account-key', 'peers']) {
        sessionStorage.removeItem(key)
    }
}

export function setWebClientAccountApi(apiServer) {
    clearWebClientAccount()
    sessionStorage.setItem('api-server', apiServer)
}

export function getWebClientNetworkOption(name) {
    const value = sessionStorage.getItem(name)
    if (name === 'key') {
        const manualServer = sessionStorage.getItem('custom-rendezvous-server')
        if (value || (value === '' && manualServer)) return value
        if (!manualServer || matchesRendezvous(manualServer, sessionStorage.getItem('account-id-server'))) return sessionStorage.getItem('account-key')
        return null
    }
    return value ?? (name === 'custom-rendezvous-server' ? sessionStorage.getItem('account-id-server') : null)
}

export function isSharedAccountOption(name) {
    return sharedLaunch && sharedAccountOptions.has(name)
}


export function readManagedLaunchToken(expectedSession = launchSession) {
    if (!/^[a-f0-9]{32}$/.test(expectedSession)) return undefined
    try {
        const session = JSON.parse(localStorage.getItem('capylink-web-token') || 'null')
        if (session?.origin === location.origin && session.launchSession === expectedSession && typeof session.token === 'string') {
            return session.token || undefined
        }
    } catch {
        // A malformed session cannot be reused.
    }
    return undefined
}

export let sharedTarget

export function decodeSharedPassword(encoded) {
    return new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(stringToUint8Array(window.atob(encoded)))
}

async function redeemSharedTarget() {
    const apiServer = window.capylinkWebClientApiServer
    if (typeof apiServer !== 'string') return null
    const controller = new AbortController()
    const timeout = window.setTimeout(() => controller.abort(), 15000)
    try {
        const response = await fetch(apiServer + '/api/shared-peer', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ share_token: shareToken }),
            signal: controller.signal,
        })
        if (!response.ok) return null
        const { code, data } = await response.json()
        const server = data?.ws_host || data?.id_server
        if (code !== 0 || typeof server !== 'string' || !server || typeof data.key !== 'string') return null
        const peer = data.peer
        const id = peer?.info?.id
        if (typeof id !== 'string' || !id || typeof peer.tmppwd !== 'string') return null
        decodeSharedPassword(peer.tmppwd)
        const currentToken = launchParams().get('share_token')
        if (currentToken !== null && currentToken !== shareToken) return null
        sharedTarget = {
            id,
            server,
            key: data.key,
            relay: typeof data.relay_server === 'string' ? data.relay_server : '',
            passwordBase64: peer.tmppwd,
            options: { info: peer.info },
        }
        return sharedTarget
    } catch {
        return null
    } finally {
        window.clearTimeout(timeout)
    }
}

const managedPasswordKey = (target, session = launchSession) => 'capylink-managed-peer-password:' + JSON.stringify([session, location.origin, target.server, target.key, target.id])

export function loadManagedPassword(target, session = launchSession) {
    const password = localStorage.getItem(managedPasswordKey(target, session))
    return password ? { password, remember: true } : {}
}

export function saveManagedPassword(target, password, expectedPassword, session = launchSession) {
    const key = managedPasswordKey(target, session)
    const update = () => {
        if (!readManagedLaunchToken(session)) return
        if (typeof password === 'string' && password) {
            localStorage.setItem(key, password)
            if (!readManagedLaunchToken(session)) localStorage.removeItem(key)
        } else if (typeof expectedPassword === 'string' && localStorage.getItem(key) === expectedPassword) localStorage.removeItem(key)
    }
    if (navigator.locks) void navigator.locks.request(key, update).catch(() => undefined)
    else update()
}

export async function resolveManagedCredential(token, id, { salt, challenge }, peerKey) {
    if (!salt || !challenge) return
    try {
        const response = await fetch(new URL('/api/admin/my/peer/device-credential', location.origin), {
            method: 'POST',
            headers: { 'Content-Type': 'application/json', 'api-token': token },
            body: JSON.stringify({ id, salt, peer_key: peerKey, challenge }),
            // Send the page Origin even under a no-referrer policy.
            mode: 'cors',
            credentials: 'omit',
            redirect: 'error',
            cache: 'no-store',
            signal: AbortSignal.timeout(5000),
        })
        if (response.status === 401) return null
        if (!response.ok) return
        const result = await response.json()
        if (result?.code !== 0 || typeof result.data !== 'string') return
        const answer = decodeBase64(result.data)
        if (answer.length === 32) return answer
    } catch {
        return
    }
}

let serverConfigRequest
export function getServerConf(token) {
    const apiServer = window.capylinkWebClientApiServer || sessionStorage.getItem('api-server') || location.origin
    if (!token || !apiServer || managedLaunch) {
        return
    }
    if (serverConfigRequest?.token === token && serverConfigRequest.apiServer === apiServer) {
        return serverConfigRequest.result
    }
    const result = fetch(apiServer.replace(/\/+$/, '') + "/api/server-config", {
            method: 'POST',
            headers: {
                'Content-Type': 'application/json',
                'Authorization': 'Bearer ' + token
            },
            redirect: 'error',
            signal: AbortSignal.timeout(5000),
        }
    ).then(res => res.ok ? res.json() : undefined).then(res => {
        if (res?.code === 0 && sessionStorage.getItem('access_token') === token &&
            (window.capylinkWebClientApiServer || sessionStorage.getItem('api-server') || location.origin) === apiServer) {
            const server = res.data.ws_host || res.data.id_server
            if (typeof server === 'string' && typeof res.data.key === 'string') {
                const previousServer = getWebClientNetworkOption('custom-rendezvous-server')
                const previousKey = getWebClientNetworkOption('key')
                sessionStorage.setItem('account-id-server', server)
                sessionStorage.setItem('account-key', res.data.key)
                for (const name of ordinaryNetworkOptions) sessionStorage.removeItem(name)
                if (previousServer !== getWebClientNetworkOption('custom-rendezvous-server') ||
                    previousKey !== getWebClientNetworkOption('key')) sessionStorage.removeItem('peers')
            }
            if (res.data.peers && matchesRendezvous(getWebClientNetworkOption('custom-rendezvous-server') || '', server) &&
                getWebClientNetworkOption('key') === res.data.key) importServerPeers(res.data.peers)
            return { ...res.data, apiServer }
        }
    }).catch(() => undefined).finally(() => {
        if (serverConfigRequest?.result === result) serverConfigRequest = undefined
    })
    serverConfigRequest = { apiServer, token, result }
    return result
}

function importServerPeers(peers) {
    try {
        const saved = Object.assign(Object.create(null), JSON.parse(sessionStorage.getItem('peers')))
        let added = false
        for (const [id, peer] of Object.entries(peers)) {
            if (!saved[id]) {
                saved[id] = peer
                added = true
            } else {
                saved[id].info = peer.info
            }
            if (peer.info?.hash && !saved[id].password) {
                try {
                    const decoded = window.atob(peer.info.hash)
                    saved[id].password = stringToUint8Array(decoded).toString()
                    saved[id].remember = true
                } catch {
                    // One invalid password must not block other devices.
                }
            }
        }
        sessionStorage.setItem('peers', JSON.stringify(saved))
        if (added && !window.curConn) window.location.reload()
    } catch {
        // Import is optional. It must not invalidate the authenticated server configuration.
    }
}

export function initializeWebClient() {
    window._gwen = { kv: {} }
    getQueryVariable()

    if (!managedLaunch && !sharedLaunch) {
        const configuredApi = window.capylinkWebClientAccountApiServer || location.origin
        if (sessionStorage.getItem('webclient-config-api-server') !== configuredApi) {
            setWebClientAccountApi(configuredApi)
            sessionStorage.setItem('webclient-config-api-server', configuredApi)
        }
    }

    let id = window._gwen.kv.id || ''
    if (id && !managedLaunch && !sharedLaunch) {
        try {
            id = decodeURIComponent(id)
        } catch {
            // 保留无法解码的原始 ID，继续处理其他参数。
        }
        localStorage.setItem('remote-id', id)
    }
    window.capylinkSharedTargetReady = shareToken?.trim() ? redeemSharedTarget() : null
    window.addEventListener('hashchange', () => {
        const next = launchParams()
        const nextToken = next.get('share_token')
        const changedShare = nextToken !== null && nextToken !== shareToken
        const changedManaged = nextToken === null && next.get('managed') === '1' &&
            (!managedLaunch || next.get('id') !== launch.get('id') || (next.get('launch_session') || '') !== launchSession)
        const changedOrdinary = nextToken === null && next.get('managed') !== '1' &&
            (sharedLaunch || managedLaunch || (next.has('id') && next.get('id') !== launch.get('id')))
        if (changedShare || changedManaged || changedOrdinary) {
            sharedTarget = undefined
            window.curConn?.close()
            window.location.reload()
        }
    })

    const brandName = translate(navigator.language, "capylink");
    document.title = brandName;
    document.querySelector('meta[name="apple-mobile-web-app-title"]')?.setAttribute("content", brandName);
}
