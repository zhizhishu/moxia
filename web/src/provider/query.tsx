'use client';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { useEffect, useState } from 'react';
import { setSharedQueryClient } from '@/api/client';

// 会话隔离用的共享 QueryClient：QueryProvider 挂载时登记，认证切换
// 时 auth-store 通过 api/client 的注册表同步取消在途请求并清空用户缓存。
export { getSharedQueryClient, resetUserCaches } from '@/api/client';

function createQueryClient() {
    return new QueryClient({
        defaultOptions: {
            queries: {
                staleTime: 30 * 1000,
                refetchOnWindowFocus: false,
            },
        },
    });
}

export default function QueryProvider({ children }: { children: React.ReactNode }) {
    const [queryClient] = useState(createQueryClient);

    useEffect(() => {
        setSharedQueryClient(queryClient);
        return () => setSharedQueryClient(null);
    }, [queryClient]);

    return (
        <QueryClientProvider client={queryClient}>
            {children}
        </QueryClientProvider>
    );
}
