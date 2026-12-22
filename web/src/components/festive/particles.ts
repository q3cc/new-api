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
export type FestiveEffect = 'snow' | 'fireworks' | 'confetti'

export type Stage = {
  width: number
  height: number
  /** Phone-sized stages get fewer and smaller particles. */
  compact: boolean
}

/** Advances an effect by `elapsed` seconds and draws it on a cleared stage. */
export type Painter = (
  context: CanvasRenderingContext2D,
  stage: Stage,
  elapsed: number
) => void

const FULL_TURN = Math.PI * 2

function between(min: number, max: number): number {
  return min + Math.random() * (max - min)
}

function pick<T>(items: readonly T[]): T {
  return items[Math.floor(Math.random() * items.length)]
}

/** How many particles suit a stage: by area, within a cap. */
export function particleCount(effect: FestiveEffect, stage: Stage): number {
  if (effect === 'fireworks') return stage.compact ? 54 : 108
  const perParticle = effect === 'snow' ? 9_000 : 22_000
  const cap = effect === 'snow' ? 130 : 56
  const wanted = Math.round((stage.width * stage.height) / perParticle)
  return Math.min(wanted, stage.compact ? Math.round(cap / 3) : cap)
}

const SPRITE_SIZE = 64

function drawSprite(
  color: string,
  draw: (context: CanvasRenderingContext2D) => void
): HTMLCanvasElement {
  const sprite = document.createElement('canvas')
  sprite.width = SPRITE_SIZE
  sprite.height = SPRITE_SIZE
  const context = sprite.getContext('2d')
  if (context) {
    context.translate(SPRITE_SIZE / 2, SPRITE_SIZE / 2)
    context.fillStyle = color
    context.strokeStyle = color
    draw(context)
  }
  return sprite
}

function drawSoftFlake(context: CanvasRenderingContext2D) {
  context.shadowColor = String(context.fillStyle)
  context.shadowBlur = 10
  context.beginPath()
  context.arc(0, 0, SPRITE_SIZE / 2 - 12, 0, FULL_TURN)
  context.fill()
}

function drawCrystal(context: CanvasRenderingContext2D) {
  const arm = SPRITE_SIZE / 2 - 4
  context.lineWidth = 3.4
  context.lineCap = 'round'
  context.beginPath()
  for (let index = 0; index < 6; index++) {
    context.rotate(FULL_TURN / 6)
    context.moveTo(0, 0)
    context.lineTo(0, -arm)
    for (const [at, length] of [
      [0.48, 0.3],
      [0.74, 0.2],
    ]) {
      context.moveTo(-arm * length, -arm * (at + length))
      context.lineTo(0, -arm * at)
      context.lineTo(arm * length, -arm * (at + length))
    }
  }
  context.stroke()
}

type Flake = {
  x: number
  y: number
  size: number
  speed: number
  sway: number
  phase: number
  spin: number
  alpha: number
  crystal: boolean
}

function newFlake(stage: Stage, y: number): Flake {
  const depth = Math.random()
  const crystal = depth > 0.8
  return {
    x: Math.random() * stage.width,
    y,
    size: crystal ? between(11, 17) : 3 + depth * 5,
    speed: 18 + depth * 42,
    sway: between(6, 22),
    phase: Math.random() * FULL_TURN,
    spin: between(-0.5, 0.5),
    alpha: 0.4 + depth * 0.5,
    crystal,
  }
}

function snowPainter(color: string): Painter {
  const soft = drawSprite(color, drawSoftFlake)
  const crystal = drawSprite(color, drawCrystal)
  let flakes: Flake[] = []
  let time = 0
  return (context, stage, elapsed) => {
    time += elapsed
    const count = particleCount('snow', stage)
    while (flakes.length < count) {
      flakes.push(newFlake(stage, Math.random() * stage.height))
    }
    flakes = flakes
      .slice(0, count)
      .map((flake) =>
        flake.y > stage.height + 20 ? newFlake(stage, -20) : flake
      )
    const wind = Math.sin(time * 0.18) * 14
    for (const flake of flakes) {
      flake.y += flake.speed * elapsed
      flake.x += wind * (flake.speed / 60) * elapsed
      if (flake.x < -20) flake.x = stage.width + 20
      if (flake.x > stage.width + 20) flake.x = -20
      const x = flake.x + Math.sin(time * 0.8 + flake.phase) * flake.sway
      context.save()
      context.globalAlpha = flake.alpha
      context.translate(x, flake.y)
      if (flake.crystal) context.rotate(flake.phase + time * flake.spin)
      context.drawImage(
        flake.crystal ? crystal : soft,
        -flake.size / 2,
        -flake.size / 2,
        flake.size,
        flake.size
      )
      context.restore()
    }
  }
}

const GOLD = ['#ffd257', '#ffb02e', '#ffe9ae'] as const
const RED = ['#ff5b45', '#ff7a55', '#ff3d3d'] as const
/** Seconds between launches; slow enough to stay in the background. */
const LAUNCH_GAP = { min: 0.9, max: 2 }
const DRAG = 1.9
const GRAVITY = 42

type Rocket = { x: number; y: number; targetY: number; speed: number }
type Spark = {
  x: number
  y: number
  vx: number
  vy: number
  age: number
  life: number
  color: string
}

function burst(rocket: Rocket, stage: Stage): Spark[] {
  const reach =
    Math.min(stage.width, stage.height) *
    (stage.compact ? between(0.24, 0.32) : between(0.19, 0.29))
  const count = particleCount('fireworks', stage)
  const golden = Math.random() < 0.6
  const outer = pick(golden ? GOLD : RED)
  const inner = pick(golden ? RED : GOLD)
  return Array.from({ length: count }, (_, index) => {
    // Two shells: a full outer bloom and a smaller heart of the other color.
    const heart = index % 3 === 0
    const angle = (index / count) * FULL_TURN + between(-0.06, 0.06)
    const speed = reach * DRAG * (heart ? between(0.2, 0.45) : between(0.62, 1))
    return {
      x: rocket.x,
      y: rocket.y,
      vx: Math.cos(angle) * speed,
      vy: Math.sin(angle) * speed,
      age: 0,
      life: between(1.3, 2.2),
      color: heart ? inner : outer,
    }
  })
}

function fireworksPainter(): Painter {
  let rockets: Rocket[] = []
  let sparks: Spark[] = []
  let untilLaunch = 0.4
  return (context, stage, elapsed) => {
    untilLaunch -= elapsed
    if (untilLaunch <= 0) {
      untilLaunch =
        between(LAUNCH_GAP.min, LAUNCH_GAP.max) * (stage.compact ? 1.4 : 1)
      // Launch toward the sides, clear of the headline and the sign-in form.
      const side = between(0.06, stage.compact ? 0.42 : 0.3)
      rockets.push({
        x: stage.width * (Math.random() < 0.5 ? side : 1 - side),
        y: stage.height,
        targetY: stage.height * between(0.14, 0.4),
        speed: stage.height * between(0.55, 0.7),
      })
    }

    context.lineCap = 'round'
    context.lineWidth = 2
    context.strokeStyle = GOLD[0]
    for (const rocket of rockets) {
      rocket.y -= rocket.speed * elapsed
      context.globalAlpha = 0.7
      context.beginPath()
      context.moveTo(rocket.x, rocket.y)
      context.lineTo(rocket.x, rocket.y + 16)
      context.stroke()
      if (rocket.y <= rocket.targetY) sparks.push(...burst(rocket, stage))
    }
    rockets = rockets.filter((rocket) => rocket.y > rocket.targetY)

    const slowdown = Math.exp(-DRAG * elapsed)
    for (const spark of sparks) {
      spark.age += elapsed
      spark.vx *= slowdown
      spark.vy = spark.vy * slowdown + GRAVITY * elapsed
      spark.x += spark.vx * elapsed
      spark.y += spark.vy * elapsed
      const left = Math.max(0, 1 - spark.age / spark.life)
      context.strokeStyle = spark.color
      context.beginPath()
      context.moveTo(spark.x, spark.y)
      context.lineTo(spark.x - spark.vx * 0.09, spark.y - spark.vy * 0.09)
      // A wide faint stroke under a thin bright one gives the spark its glow.
      context.globalAlpha = left * 0.22
      context.lineWidth = 3 + left * 6
      context.stroke()
      context.globalAlpha = left
      context.lineWidth = 0.8 + left * 1.8
      context.stroke()
    }
    sparks = sparks.filter((spark) => spark.age < spark.life)
    context.globalAlpha = 1
  }
}

/** Deeper than the firework colors, so the paper shows on a light page. */
const PAPER = ['#d9981a', '#edb83f', '#c62a1c', '#e0523c'] as const

type Paper = {
  x: number
  y: number
  width: number
  height: number
  speed: number
  phase: number
  turn: number
  color: string
}

function newPaper(stage: Stage, y: number): Paper {
  return {
    x: Math.random() * stage.width,
    y,
    width: between(5, 9),
    height: between(8, 14),
    speed: between(26, 58),
    phase: Math.random() * FULL_TURN,
    turn: between(1.2, 2.6),
    color: pick(PAPER),
  }
}

function confettiPainter(): Painter {
  let papers: Paper[] = []
  let time = 0
  return (context, stage, elapsed) => {
    time += elapsed
    const count = particleCount('confetti', stage)
    while (papers.length < count) {
      papers.push(newPaper(stage, Math.random() * stage.height))
    }
    papers = papers
      .slice(0, count)
      .map((paper) =>
        paper.y > stage.height + 20 ? newPaper(stage, -20) : paper
      )
    for (const paper of papers) {
      paper.y += paper.speed * elapsed
      const flutter = paper.phase + time * paper.turn
      context.save()
      context.globalAlpha = 0.8
      context.translate(paper.x + Math.sin(flutter * 0.6) * 18, paper.y)
      context.rotate(Math.sin(flutter * 0.5) * 0.9)
      // Squashing the sheet along one axis reads as it turning in the air.
      context.scale(Math.cos(flutter), 1)
      context.fillStyle = paper.color
      context.fillRect(
        -paper.width / 2,
        -paper.height / 2,
        paper.width,
        paper.height
      )
      context.restore()
    }
  }
}

export function createPainter(effect: FestiveEffect, color: string): Painter {
  if (effect === 'snow') return snowPainter(color)
  if (effect === 'fireworks') return fireworksPainter()
  return confettiPainter()
}
