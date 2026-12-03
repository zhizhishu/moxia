'use client';

import { useId } from 'react';
import { motion } from 'motion/react';

interface LogoProps {
    size?: number | string;
    animate?: boolean;
}

export const LOGO_DRAW_END_MS = 900;

const SEAL_MAIN = '21,80 21,20 30,20 50,40 70,20 79,20 79,62 70,62 70,32.7 50,52.7 30,32.7 30,80';
const SEAL_BRANCH = '38,80 38,50 44.5,43.5 51.5,48.5 47,53.7 47,80';
const SEAL_PORTAL = '53,94 53,59 62,50 62,94';

export default function Logo({ size = 48, animate = false }: LogoProps) {
    const maskId = `moxia-seal-${useId().replace(/:/g, '')}`;
    const sizeValue = size === '100%' ? '100%' : size;

    if (animate) {
        return (
            <motion.svg
                viewBox="0 0 100 100"
                xmlns="http://www.w3.org/2000/svg"
                width={sizeValue}
                height={sizeValue}
                className="text-[#181A18] dark:text-[#EAE9E3]"
                aria-label="Moxia Logo"
            >
                <defs>
                    <mask id={maskId}>
                        <rect x="8" y="8" width="84" height="84" rx="16" fill="#FFFFFF" />
                        <polygon points={SEAL_MAIN} fill="#000000" />
                        <polygon points={SEAL_BRANCH} fill="#000000" />
                        <polygon points={SEAL_PORTAL} fill="#000000" />
                    </mask>
                </defs>
                <motion.g
                    style={{ transformOrigin: '50px 50px' }}
                    initial={{ opacity: 0.25, scale: 0.94 }}
                    animate={{ opacity: [0.25, 1, 1, 0.25], scale: [0.94, 1, 1, 0.94] }}
                    transition={{
                        duration: 1.8,
                        times: [0, 0.45, 0.8, 1],
                        ease: 'easeInOut',
                        repeat: Infinity,
                    }}
                >
                    <rect
                        x="8"
                        y="8"
                        width="84"
                        height="84"
                        rx="16"
                        fill="currentColor"
                        mask={`url(#${maskId})`}
                    />
                    <motion.rect
                        x="70"
                        y="70"
                        width="9"
                        height="10"
                        fill="#C84B31"
                        initial={{ opacity: 0.4, scale: 0.7 }}
                        animate={{ opacity: [0.4, 1, 1, 0.4], scale: [0.7, 1, 1, 0.7] }}
                        style={{ transformOrigin: '74.5px 75px' }}
                        transition={{
                            duration: 1.8,
                            times: [0.1, 0.5, 0.8, 1],
                            ease: 'easeInOut',
                            repeat: Infinity,
                        }}
                    />
                </motion.g>
            </motion.svg>
        );
    }

    return (
        <motion.svg
            viewBox="0 0 100 100"
            xmlns="http://www.w3.org/2000/svg"
            width={sizeValue}
            height={sizeValue}
            className="text-[#181A18] dark:text-[#EAE9E3]"
            aria-label="Moxia Logo"
        >
            <defs>
                <mask id={maskId}>
                    <rect x="8" y="8" width="84" height="84" rx="16" fill="#FFFFFF" />
                    <polygon points={SEAL_MAIN} fill="#000000" />
                    <polygon points={SEAL_BRANCH} fill="#000000" />
                    <polygon points={SEAL_PORTAL} fill="#000000" />
                </mask>
            </defs>
            <rect
                x="8"
                y="8"
                width="84"
                height="84"
                rx="16"
                fill="currentColor"
                mask={`url(#${maskId})`}
            />
            <rect x="70" y="70" width="9" height="10" fill="#C84B31" />
        </motion.svg>
    );
}
