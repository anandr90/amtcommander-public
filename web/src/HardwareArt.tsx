/// <reference types="vite/client" />
import { useId } from 'react';
import './hardware-art.css';

type Variant = 'fleet' | 'machine' | 'enroll' | 'console';

// Optional, build-time artwork. With no images installed the common UI renders
// the vector artwork below. No runtime requests are made for missing images.
const images = import.meta.glob<string>('../branding/{fleet,machine,enroll,console}.webp', {
  eager: true, import: 'default', query: '?url',
});

function Unit({ lines = false }: { lines?: boolean }) {
  return <g strokeLinejoin="round" strokeLinecap="round" stroke={lines ? '#d7cdb9' : '#36332c'} strokeWidth={lines ? 1.35 : 1.65}>
    <path d="M8 28 72 4 204 17 144 43Z" fill={lines ? 'none' : '#55524d'}/>
    <path d="M8 28 144 43 144 76 8 60Z" fill={lines ? 'none' : '#292926'}/>
    <path d="M144 43 204 17 204 49 144 76Z" fill={lines ? 'none' : '#373632'}/>
    {Array.from({length: 14}, (_, i) => <path key={i} d={`M${73+i*4.4} ${42+i*.50}v14`} stroke={lines ? '#a59c8c' : '#747169'}/>)}
    <circle cx="22" cy="45" r="3.8" fill="none" stroke={lines ? '#e3be72' : '#c89d56'}/>
    <path d="m34 44 10 1v4l-10-1zm16 2 10 1v4l-10-1z" fill="none" stroke={lines ? '#b9afa1' : '#afaca5'}/>
  </g>;
}

function Drawing({ variant }: { variant: Variant }) {
  const grid = useId().replace(/:/g, '');
  if (variant === 'console') return <svg viewBox="0 0 430 250" aria-hidden="true" className="hardware-art hardware-art-console">
    <defs><pattern id={grid} width="15" height="15" patternUnits="userSpaceOnUse"><circle cx="2" cy="2" r=".8" fill="#766e5e"/></pattern></defs>
    <rect width="430" height="250" fill={`url(#${grid})`} opacity=".45"/>
    <g stroke="#dfd7c7" fill="none" strokeWidth="2" strokeLinejoin="round"><path d="m26 75 134-53 7 3v102l-134 57-7-4z"/><path d="m33 78 134-53M33 78v106m6-103 120-47v88L39 174zM86 163v24l-31 13 45 9 30-14-30-8v-30"/></g>
    <g transform="translate(252 145) scale(.82)"><Unit lines/></g>
    <g stroke="#ddb45f" fill="none" strokeWidth="2"><path d="M113 202v17h82m18 0h84v-18"/><path d="M195 212h14v14h-14z"/></g>
  </svg>;
  if (variant === 'enroll') return <svg viewBox="0 0 420 142" aria-hidden="true" className="hardware-art hardware-art-enroll">
    <g stroke="#292622" fill="none" strokeWidth="2.6" strokeLinejoin="round"><rect x="8" y="26" width="142" height="83" rx="9"/><path d="M22 94V49h29v-9h17v-8h24v8h17v9h27v45z"/>
    {Array.from({length:8},(_,i)=><path key={i} d={`M${48+i*9} 84V70`} stroke="#ad862e" strokeWidth="4"/>)}</g>
    <path d="M180 26v80" stroke="#514a40"/><g transform="translate(195 33)"><Unit/></g>
  </svg>;
  if (variant === 'machine') return <svg viewBox="0 0 220 83" aria-hidden="true" className="hardware-art hardware-art-machine"><Unit/></svg>;
  return <svg viewBox="0 0 455 224" aria-hidden="true" className="hardware-art hardware-art-fleet">
    <g transform="translate(249 45)"><Unit/></g><g transform="translate(160 68)"><Unit/></g><g transform="translate(161 32)"><Unit/></g><g transform="translate(13 110)"><Unit/></g>
  </svg>;
}

export function HardwareArt({variant}: { variant: Variant }) {
  const url = images[`../branding/${variant}.webp`];
  if (!url) return <Drawing variant={variant}/>;
  const [width,height] = {fleet:[823,399], machine:[386,168], enroll:[602,230], console:[613,392]}[variant];
  return <img className={`hardware-art hardware-art-${variant}`} alt="" aria-hidden="true" draggable={false}
    src={url} width={width} height={height} decoding="async"/>;
}
