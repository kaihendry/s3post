document.addEventListener('DOMContentLoaded', () => {
  const form = document.getElementById('uploadForm')
  const uploadFile = document.getElementById('uploadFile')
  const filenameInput = document.getElementById('filename')
  const uploadButton = document.getElementById('uploadButton')
  const cancelButton = document.getElementById('cancelButton')
  const progressWrap = document.getElementById('progressWrap')
  const progressBar = document.getElementById('progress')
  const progressText = document.getElementById('progressText')
  const resultEl = document.getElementById('result')
  const previewEl = document.getElementById('preview')
  const bucket = form.dataset.bucket || ''

  let activeXhr = null
  let previewObjectURL = null
  let pollTimer = null

  function stopPolling() {
    if (pollTimer) {
      clearTimeout(pollTimer)
      pollTimer = null
    }
  }

  function expectedTranscodedKey(key) {
    const dotIdx = key.lastIndexOf('.')
    if (dotIdx <= 0) return null
    const base = key.slice(0, dotIdx)
    switch (key.slice(dotIdx).toLowerCase()) {
      case '.mov':
        return `${base}.mp4`
      case '.jpg':
      case '.jpeg':
        return `${base}.avif`
      case '.heic':
        return `${base}.jpg`
      default:
        return null
    }
  }

  function renderResultLink(label, key, noteText) {
    const publicURL = `https://${bucket}/${key}`
    resultEl.replaceChildren()

    const line = document.createElement('p')
    line.append(`${label}: `)
    const link = document.createElement('a')
    link.href = publicURL
    link.target = '_blank'
    link.rel = 'noopener noreferrer'
    link.textContent = key
    line.appendChild(link)

    if (navigator.clipboard) {
      const copyBtn = document.createElement('button')
      copyBtn.type = 'button'
      copyBtn.textContent = 'Copy URL'
      copyBtn.style.marginLeft = '0.5rem'
      copyBtn.addEventListener('click', async () => {
        try {
          await navigator.clipboard.writeText(publicURL)
          copyBtn.textContent = 'Copied!'
          setTimeout(() => { copyBtn.textContent = 'Copy URL' }, 2000)
        } catch {
          copyBtn.textContent = 'Copy failed'
        }
      })
      line.appendChild(copyBtn)
    }

    resultEl.appendChild(line)
    if (noteText) {
      const note = document.createElement('p')
      note.textContent = noteText
      resultEl.appendChild(note)
    }
  }

  function pollForTranscoded(transcodedKey, attemptsLeft = 300) {
    stopPolling()
    if (attemptsLeft <= 0) return
    pollTimer = setTimeout(async () => {
      try {
        const res = await fetch(`/status?key=${encodeURIComponent(transcodedKey)}`)
        if (res.ok) {
          const { ready } = await res.json()
          if (ready) {
            renderResultLink('Ready', transcodedKey, 'Transcoding complete — the original link also 301-redirects here.')
            return
          }
        }
      } catch {
        // Ignore transient network errors and retry.
      }
      pollForTranscoded(transcodedKey, attemptsLeft - 1)
    }, 3000)
  }

  function formatBytes(bytes) {
    if (!Number.isFinite(bytes) || bytes < 0) return '0 B'
    const units = ['B', 'KB', 'MB', 'GB']
    let unit = 0
    let val = bytes
    while (val >= 1024 && unit < units.length - 1) {
      val /= 1024
      unit++
    }
    return `${val.toFixed(unit === 0 ? 0 : 1)} ${units[unit]}`
  }

  function clearPreview() {
    if (previewObjectURL) {
      URL.revokeObjectURL(previewObjectURL)
      previewObjectURL = null
    }
    previewEl.replaceChildren()
    previewEl.hidden = true
  }

  function showPreview(file) {
    clearPreview()
    if (!file) return
    if (!file.type.startsWith('image/') && !file.type.startsWith('video/')) return

    previewObjectURL = URL.createObjectURL(file)
    if (file.type.startsWith('image/')) {
      const img = document.createElement('img')
      img.src = previewObjectURL
      img.alt = file.name
      previewEl.appendChild(img)
      previewEl.hidden = false
    } else if (file.type.startsWith('video/')) {
      const video = document.createElement('video')
      video.src = previewObjectURL
      video.controls = true
      video.playsInline = true
      video.muted = true
      previewEl.appendChild(video)
      previewEl.hidden = false
    }
  }

  function setStatus(message, isError = false) {
    resultEl.replaceChildren()
    const p = document.createElement('p')
    if (isError) p.className = 'error'
    p.textContent = message
    resultEl.appendChild(p)
  }

  function setProgress(loaded, total, startedAt) {
    progressWrap.hidden = false
    if (total > 0) {
      const pct = Math.min(100, Math.round((loaded / total) * 100))
      progressBar.max = 100
      progressBar.value = pct
      const elapsedSec = Math.max(0.1, (performance.now() - startedAt) / 1000)
      const rate = loaded / elapsedSec
      progressText.textContent = `${pct}% — ${formatBytes(loaded)} / ${formatBytes(total)} (${formatBytes(rate)}/s)`
    } else {
      progressBar.removeAttribute('value')
      progressText.textContent = `Uploading... ${formatBytes(loaded)}`
    }
  }

  function buildKey(file, customName) {
    const ymd = new Date().toISOString().slice(0, 10)
    const trimmed = customName.trim()
    if (!trimmed) {
      return `${ymd}/${file.name}`
    }
    const dotIdx = file.name.lastIndexOf('.')
    const ext = dotIdx > 0 ? file.name.slice(dotIdx) : ''
    if (ext && trimmed.toLowerCase().endsWith(ext.toLowerCase())) {
      return `${ymd}/${trimmed}`
    }
    return `${ymd}/${trimmed}${ext}`
  }

  function uploadWithProgress(url, file, contentType, cacheControl) {
    return new Promise((resolve, reject) => {
      const xhr = new XMLHttpRequest()
      activeXhr = xhr
      const startedAt = performance.now()

      xhr.open('PUT', url)
      xhr.setRequestHeader('Content-Type', contentType)
      if (cacheControl) {
        xhr.setRequestHeader('Cache-Control', cacheControl)
      }

      xhr.upload.addEventListener('progress', (e) => {
        if (e.lengthComputable) {
          setProgress(e.loaded, e.total, startedAt)
        } else {
          setProgress(e.loaded, 0, startedAt)
        }
      })

      xhr.addEventListener('load', () => {
        activeXhr = null
        if (xhr.status >= 200 && xhr.status < 300) {
          setProgress(file.size, file.size, startedAt)
          resolve()
        } else {
          reject(new Error(`upload failed: HTTP ${xhr.status}`))
        }
      })

      xhr.addEventListener('error', () => {
        activeXhr = null
        reject(new Error('network error during upload (check connection or S3 CORS)'))
      })

      xhr.addEventListener('abort', () => {
        activeXhr = null
        reject(new Error('upload cancelled'))
      })

      xhr.send(file)
    })
  }

  function onFileChange() {
    const file = uploadFile.files[0]
    uploadButton.disabled = !file
    showPreview(file)
  }

  uploadFile.addEventListener('change', onFileChange)

  window.addEventListener('paste', (e) => {
    if (e.clipboardData && e.clipboardData.files && e.clipboardData.files.length > 0) {
      uploadFile.files = e.clipboardData.files
      onFileChange()
    }
  })

  cancelButton.addEventListener('click', () => {
    if (activeXhr) {
      activeXhr.abort()
    }
  })

  form.addEventListener('reset', () => {
    stopPolling()
    if (activeXhr) {
      activeXhr.abort()
    }
    uploadButton.disabled = true
    cancelButton.hidden = true
    progressWrap.hidden = true
    progressBar.value = 0
    progressText.textContent = ''
    resultEl.replaceChildren()
    clearPreview()
  })

  form.addEventListener('submit', async (e) => {
    e.preventDefault()
    const file = uploadFile.files[0]
    if (!file) return

    stopPolling()
    uploadButton.disabled = true
    cancelButton.hidden = false
    progressBar.value = 0
    progressText.textContent = 'Preparing upload...'
    progressWrap.hidden = false
    resultEl.replaceChildren()

    const key = buildKey(file, filenameInput.value)
    const contentType = file.type || 'application/octet-stream'

    try {
      const presignRes = await fetch(
        `/presign?key=${encodeURIComponent(key)}&contentType=${encodeURIComponent(contentType)}`
      )
      if (!presignRes.ok) {
        const msg = await presignRes.text()
        throw new Error(`presign failed (${presignRes.status}): ${msg.trim()}`)
      }
      const { url, cacheControl } = await presignRes.json()

      await uploadWithProgress(url, file, contentType, cacheControl)

      cancelButton.hidden = true
      progressText.textContent = `Uploaded ${formatBytes(file.size)}`

      const publicURL = `https://${bucket}/${key}`
      const transcodedKey = expectedTranscodedKey(key)

      renderResultLink(
        'Uploaded',
        key,
        transcodedKey
          ? 'Transcoding in background — link works now and will 301-redirect once ready.'
          : 'Processing in background — you will be emailed when done.'
      )

      const notifyRes = await fetch('/notify', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          URL: publicURL,
          Bucket: bucket,
          Key: key,
          ContentType: contentType,
        }),
      })
      if (!notifyRes.ok) {
        const warn = document.createElement('p')
        warn.className = 'error'
        warn.textContent = `Uploaded, but background processing trigger failed (HTTP ${notifyRes.status}).`
        resultEl.appendChild(warn)
      } else if (transcodedKey) {
        pollForTranscoded(transcodedKey)
      }
    } catch (err) {
      cancelButton.hidden = true
      progressWrap.hidden = true
      setStatus(`Error: ${err.message}`, true)
      uploadButton.disabled = false
    }
  })
})
