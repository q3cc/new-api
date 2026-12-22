/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { useEffect, useRef } from 'react'

import { useTheme } from '@/context/theme-provider'
import { cn } from '@/lib/utils'

import { createPainter, type FestiveEffect } from './particles'

const COMPACT_WIDTH = 768

type FestiveCanvasProps = {
  effect: FestiveEffect
  className?: string
}

/** Plays an effect while its tab is visible and the canvas is on screen. */
export function FestiveCanvas(props: FestiveCanvasProps) {
  const canvasRef = useRef<HTMLCanvasElement>(null)
  const { resolvedTheme } = useTheme()

  useEffect(() => {
    const canvas = canvasRef.current
    const context = canvas?.getContext('2d')
    if (!canvas || !context) return
    // Snow takes its color from CSS, which knows the page behind it.
    const paint = createPainter(props.effect, getComputedStyle(canvas).color)
    let frame = 0
    let last: number | null = null
    let onScreen = true

    const draw = (now: number) => {
      const elapsed = last === null ? 0 : Math.min(0.05, (now - last) / 1000)
      last = now
      const ratio = Math.min(window.devicePixelRatio || 1, 1.5)
      const width = canvas.clientWidth
      const height = canvas.clientHeight
      const pixelWidth = Math.round(width * ratio)
      const pixelHeight = Math.round(height * ratio)
      if (canvas.width !== pixelWidth) canvas.width = pixelWidth
      if (canvas.height !== pixelHeight) canvas.height = pixelHeight
      context.setTransform(ratio, 0, 0, ratio, 0, 0)
      context.clearRect(0, 0, width, height)
      paint(context, { width, height, compact: width < COMPACT_WIDTH }, elapsed)
      frame = window.requestAnimationFrame(draw)
    }
    const playOrPause = () => {
      window.cancelAnimationFrame(frame)
      last = null
      if (onScreen && !document.hidden) {
        frame = window.requestAnimationFrame(draw)
      }
    }

    const intersection = new IntersectionObserver(([entry]) => {
      onScreen = entry?.isIntersecting ?? true
      playOrPause()
    })
    intersection.observe(canvas)
    document.addEventListener('visibilitychange', playOrPause)
    playOrPause()
    return () => {
      window.cancelAnimationFrame(frame)
      intersection.disconnect()
      document.removeEventListener('visibilitychange', playOrPause)
    }
  }, [props.effect, resolvedTheme])

  return (
    <canvas ref={canvasRef} className={cn('festive-canvas', props.className)} />
  )
}
