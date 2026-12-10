'use client';

import { useState } from 'react';
import { Plus, Search, X } from 'lucide-react';
import { motion, AnimatePresence } from 'motion/react';
import {
    MorphingDialog,
    MorphingDialogTrigger,
    MorphingDialogContainer,
    MorphingDialogContent,
} from '@/components/ui/morphing-dialog';
import { buttonVariants } from '@/components/ui/button';
import { useNavStore, type NavItem } from '../navbar/nav-store';
import { CreateDialogContent as ChannelCreateContent } from '@/components/modules/channel/Create';
import { CreateDialogContent as ModelCreateContent } from '@/components/modules/model/Create';
import { useSearchStore } from './search-store';
import { TOOLBAR_PAGES, type ToolbarPage } from './view-options-store';
import { ToolbarViewMenu } from './view-menu';

function isToolbarPage(item: NavItem): item is ToolbarPage {
    return (TOOLBAR_PAGES as readonly NavItem[]).includes(item);
}

function CreateDialogContent({ activeItem }: { activeItem: ToolbarPage }) {
    switch (activeItem) {
        case 'channel':
            return <ChannelCreateContent />;
        case 'model':
            return <ModelCreateContent />;
    }
}

export function Toolbar() {
    const { activeItem } = useNavStore();
    const toolbarItem = isToolbarPage(activeItem) ? activeItem : null;
    const searchTerm = useSearchStore((s) => (toolbarItem ? s.searchTerms[toolbarItem] || '' : ''));
    const setSearchTerm = useSearchStore((s) => s.setSearchTerm);
    const [expandedSearchItem, setExpandedSearchItem] = useState<ToolbarPage | null>(null);
    const searchExpanded = expandedSearchItem === toolbarItem;

    if (!toolbarItem) return null;
    // The channel create dialog owns its own header/body padding (one WebKit scroll
    // owner), so only that branch drops the shell padding and gets the definite mobile
    // height. Every other module keeps the original geometry byte for byte, and
    // MorphingDialogContent's cn()/tailwind-merge still resolves the max-height it puts
    // on the shell itself.
    const createDialogClassName = toolbarItem === 'channel'
        ? 'flex h-[calc(100dvh-2rem)] max-h-[calc(100dvh-2rem)] sm:h-fit sm:max-h-[calc(100dvh-3rem)] p-0 sm:p-0 w-[calc(100vw-1rem)] max-w-4xl flex-col overflow-hidden rounded-3xl bg-card text-card-foreground shadow-sm md:w-fit md:max-w-[calc(100vw-2rem)]'
        : 'flex max-h-[calc(100dvh-1rem)] w-[calc(100vw-1rem)] max-w-4xl flex-col overflow-hidden rounded-3xl bg-card px-4 py-4 text-card-foreground shadow-sm md:w-fit md:max-w-[calc(100vw-2rem)] md:px-6';

    return (
        <AnimatePresence mode="wait">
            <motion.div
                key="toolbar"
                initial={{ opacity: 0, scale: 0.9 }}
                animate={{ opacity: 1, scale: 1 }}
                exit={{ opacity: 0, scale: 0.9 }}
                transition={{ duration: 0.2 }}
                className="flex items-center gap-2"
            >
                {/* 搜索按钮/展开框
                    移动端（<640px）：槽位/壳子 44px 高，壳子用不透明+磨砂背景浮在内容之上、
                    宽度按视口封顶并给右侧按钮留位，关闭按钮是真实的 44x44 目标。所有新增的
                    底色/模糊/阴影/层级/宽度都用 max-sm: 限定，桌面几何保持原样。 */}
                <div className="relative h-9 w-9 max-sm:h-11 max-sm:w-11">
                    {!searchExpanded ? (
                        <motion.button
                            layoutId="search-box"
                            type="button"
                            aria-label={toolbarItem === 'channel' ? '搜索渠道' : toolbarItem === 'model' ? '搜索模型' : '搜索'}
                            title={toolbarItem === 'channel' ? '搜索本页渠道' : toolbarItem === 'model' ? '搜索本页模型' : '搜索本页'}
                            onClick={() => setExpandedSearchItem(toolbarItem)}
                            className={buttonVariants({ variant: "ghost", size: "icon", className: "absolute inset-0 rounded-xl transition-none hover:bg-transparent text-muted-foreground hover:text-foreground" })}
                        >
                            <motion.span layout="position"><Search className="size-4 transition-colors duration-300" /></motion.span>
                        </motion.button>
                    ) : (
                        <motion.div
                            layoutId="search-box"
                            className="absolute right-0 top-0 flex items-center gap-2 h-9 rounded-xl border px-3 max-sm:h-11 max-sm:w-[min(calc(100vw-2rem),14rem)] max-sm:bg-popover/95 max-sm:pr-1 max-sm:shadow-sm max-sm:backdrop-blur-md max-sm:z-10"
                            transition={{ type: 'spring', stiffness: 400, damping: 30 }}
                        >
                            <motion.span layout="position"><Search className="size-4 text-muted-foreground shrink-0" /></motion.span>
                            <input
                                type="text"
                                value={searchTerm}
                                onChange={(e) => setSearchTerm(toolbarItem, e.target.value)}
                                autoFocus
                                className="w-36 bg-transparent text-base outline-none placeholder:text-muted-foreground max-sm:w-0 max-sm:min-w-0 max-sm:flex-1 sm:w-20 sm:text-sm"
                            />
                            {/* 关闭按钮：图标在移动端居中放进 44x44 的盒子，而不是缩成 16px 的点击区。 */}
                            <button
                                type="button"
                                aria-label="关闭搜索"
                                onClick={() => {
                                    setSearchTerm(toolbarItem, '');
                                    setExpandedSearchItem(null);
                                }}
                                className="p-1 rounded shrink-0 text-muted-foreground hover:text-foreground transition-colors max-sm:inline-flex max-sm:size-11 max-sm:items-center max-sm:justify-center"
                            >
                                <X className="size-3.5" />
                            </button>
                        </motion.div>
                    )}
                </div>

                <ToolbarViewMenu page={toolbarItem} />

                {/* 创建按钮 */}
                <MorphingDialog>
                    <MorphingDialogTrigger className={buttonVariants({ variant: "ghost", size: "icon", className: "rounded-xl transition-none hover:bg-transparent text-muted-foreground hover:text-foreground" })}>
                        <Plus className="size-4 transition-colors duration-300" />
                    </MorphingDialogTrigger>

                    <MorphingDialogContainer>
                        <MorphingDialogContent className={createDialogClassName}>
                            <CreateDialogContent activeItem={toolbarItem} />
                        </MorphingDialogContent>
                    </MorphingDialogContainer>
                </MorphingDialog>
            </motion.div>
        </AnimatePresence>
    );
}

export { useSearchStore } from './search-store';
export { useToolbarViewOptionsStore } from './view-options-store';
