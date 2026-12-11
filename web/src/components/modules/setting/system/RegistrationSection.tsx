import { HelpCircle, Mail, UserPlus } from 'lucide-react';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/animate-ui/components/animate/tooltip';
import { SettingKey, isSecretKept } from '@/api/endpoints/setting';
import { SystemCard } from './SectionPrimitives';
import type { SystemContext } from './useSystemActions';

export function renderRegistrationSection(context: SystemContext) {
    const { t, className, userRegistrationEnabled, handleUserRegistrationEnabledChange,
        emailVerificationEnabled, handleEmailVerificationEnabledChange,
        emailProvider, setEmailProvider, initialEmailProvider,
        emailSMTPHost, setEmailSMTPHost, initialEmailSMTPHost,
        emailSMTPPort, setEmailSMTPPort, initialEmailSMTPPort,
        emailSMTPUser, setEmailSMTPUser, initialEmailSMTPUser,
        emailSMTPPassword, setEmailSMTPPassword, initialEmailSMTPPassword,
        emailSMTPFrom, setEmailSMTPFrom, initialEmailSMTPFrom,
        emailSMTPFromName, setEmailSMTPFromName, initialEmailSMTPFromName,
        emailSMTPSSL, handleEmailSMTPSSLChange,
        emailHTTPBaseURL, setEmailHTTPBaseURL, initialEmailHTTPBaseURL,
        emailHTTPFrom, setEmailHTTPFrom, initialEmailHTTPFrom,
        emailHTTPAdminAuth, setEmailHTTPAdminAuth, initialEmailHTTPAdminAuth,
        emailHTTPSiteAuth, setEmailHTTPSiteAuth, initialEmailHTTPSiteAuth,
        handleSave } = context;
    return (
        <SystemCard key="registration" icon={UserPlus} title={t('sections.registration')} className={className}>
            {/* 新用户直接注册 */}
            <div className="space-y-1">
                <div className="flex items-center justify-between gap-4">
                    <div className="flex min-w-0 items-center gap-3">
                        <UserPlus className="h-5 w-5 shrink-0 text-muted-foreground" />
                        <span className="min-w-0 text-sm font-medium">{t('userRegistration.label')}</span>
                    </div>
                    <Switch
                        checked={userRegistrationEnabled}
                        onCheckedChange={handleUserRegistrationEnabledChange}
                        aria-label={t('userRegistration.label')}
                        className="shrink-0"
                    />
                </div>
                <p className="pl-8 text-xs leading-5 text-muted-foreground">{t('userRegistration.hint')}</p>
            </div>

            {/* 注册邮箱验证 */}
            <div className="grid gap-3 rounded-2xl bg-surface-region p-3" data-slot="region">
                <div className="flex items-center justify-between gap-4">
                    <div className="flex min-w-0 items-center gap-3">
                        <Mail className="h-5 w-5 shrink-0 text-muted-foreground" />
                        <span className="min-w-0 text-sm font-medium">{t('emailVerification.title')}</span>
                        <TooltipProvider>
                            <Tooltip>
                                <TooltipTrigger asChild>
                                    <HelpCircle className="size-4 text-muted-foreground cursor-help" />
                                </TooltipTrigger>
                                <TooltipContent>
                                    {t('emailVerification.hint')}
                                </TooltipContent>
                            </Tooltip>
                        </TooltipProvider>
                    </div>
                    <Switch
                        checked={emailVerificationEnabled}
                        onCheckedChange={handleEmailVerificationEnabledChange}
                        aria-label={t('emailVerification.enabled')}
                        className="shrink-0"
                    />
                </div>
                <div className="grid gap-2 border-t border-border/60 pt-3 sm:grid-cols-[180px_minmax(0,1fr)] sm:items-center">
                    <div className="flex min-w-0 items-center gap-2">
                        <span className="min-w-0 text-sm font-medium">{t('emailVerification.provider')}</span>
                        <TooltipProvider>
                            <Tooltip>
                                <TooltipTrigger asChild>
                                    <HelpCircle className="size-4 text-muted-foreground cursor-help" />
                                </TooltipTrigger>
                                <TooltipContent className="max-w-xs">
                                    {t('emailVerification.providerHint')}
                                </TooltipContent>
                            </Tooltip>
                        </TooltipProvider>
                    </div>
                    <Select
                        value={emailProvider}
                        onValueChange={(value) => {
                            setEmailProvider(value);
                            handleSave(SettingKey.EmailProvider, value, initialEmailProvider.current);
                        }}
                    >
                        <SelectTrigger aria-label={t('emailVerification.provider')} className="w-full min-w-0">
                            <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                            <SelectItem value="smtp">{t('emailVerification.providerSMTP')}</SelectItem>
                            <SelectItem value="http">{t('emailVerification.providerHTTP')}</SelectItem>
                        </SelectContent>
                    </Select>
                </div>
                {emailProvider === 'smtp' && (
                <div className="grid grid-cols-4 gap-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-6">
                    <Input
                        value={emailSMTPHost}
                        onChange={(event) => setEmailSMTPHost(event.target.value)}
                        onBlur={() => handleSave(
                            SettingKey.EmailSMTPHost,
                            emailSMTPHost,
                            initialEmailSMTPHost.current
                        )}
                        placeholder={t('emailVerification.hostPlaceholder')}
                        aria-label={t('emailVerification.host')}
                        className="rounded-xl"
                    />
                    <Input
                        type="number"
                        min="0"
                        value={emailSMTPPort}
                        onChange={(event) => setEmailSMTPPort(event.target.value)}
                        onBlur={() => handleSave(
                            SettingKey.EmailSMTPPort,
                            emailSMTPPort,
                            initialEmailSMTPPort.current
                        )}
                        placeholder={t('emailVerification.portPlaceholder')}
                        aria-label={t('emailVerification.port')}
                        className="rounded-xl"
                    />
                    <Input
                        value={emailSMTPUser}
                        onChange={(event) => setEmailSMTPUser(event.target.value)}
                        onBlur={() => handleSave(
                            SettingKey.EmailSMTPUser,
                            emailSMTPUser,
                            initialEmailSMTPUser.current
                        )}
                        placeholder={t('emailVerification.userPlaceholder')}
                        aria-label={t('emailVerification.user')}
                        className="rounded-xl"
                    />
                    <Input
                        type="password"
                        value={emailSMTPPassword}
                        onChange={(event) => setEmailSMTPPassword(event.target.value)}
                        onBlur={() => handleSave(
                            SettingKey.EmailSMTPPassword,
                            emailSMTPPassword,
                            initialEmailSMTPPassword.current
                        )}
                        placeholder={isSecretKept(initialEmailSMTPPassword.current) ? t('emailVerification.passwordKeptPlaceholder') : t('emailVerification.passwordPlaceholder')}
                        aria-label={t('emailVerification.password')}
                        autoComplete="new-password"
                        className="rounded-xl"
                    />
                    <Input
                        value={emailSMTPFrom}
                        onChange={(event) => setEmailSMTPFrom(event.target.value)}
                        onBlur={() => handleSave(
                            SettingKey.EmailSMTPFrom,
                            emailSMTPFrom,
                            initialEmailSMTPFrom.current
                        )}
                        placeholder={t('emailVerification.fromPlaceholder')}
                        aria-label={t('emailVerification.from')}
                        className="rounded-xl"
                    />
                    <Input
                        value={emailSMTPFromName}
                        onChange={(event) => setEmailSMTPFromName(event.target.value)}
                        onBlur={() => handleSave(
                            SettingKey.EmailSMTPFromName,
                            emailSMTPFromName,
                            initialEmailSMTPFromName.current
                        )}
                        placeholder={t('emailVerification.fromNamePlaceholder')}
                        aria-label={t('emailVerification.fromName')}
                        className="rounded-xl"
                    />
                </div>
                )}
                {emailProvider === 'smtp' && (
                <div className="flex items-center justify-between gap-4 border-t border-border/60 pt-3">
                    <div className="flex min-w-0 items-center gap-3">
                        <span className="min-w-0 text-sm font-medium">{t('emailVerification.ssl')}</span>
                        <TooltipProvider>
                            <Tooltip>
                                <TooltipTrigger asChild>
                                    <HelpCircle className="size-4 text-muted-foreground cursor-help" />
                                </TooltipTrigger>
                                <TooltipContent>
                                    {t('emailVerification.sslHint')}
                                </TooltipContent>
                            </Tooltip>
                        </TooltipProvider>
                    </div>
                    <Switch
                        checked={emailSMTPSSL}
                        onCheckedChange={handleEmailSMTPSSLChange}
                        aria-label={t('emailVerification.ssl')}
                        className="shrink-0"
                    />
                </div>
                )}
                {emailProvider === 'http' && (
                <div className="grid grid-cols-4 gap-2 md:grid-cols-8 lg:grid-cols-12 [&>*]:col-span-4 [&>*]:min-w-0 [&>*]:md:col-span-4 [&>*]:lg:col-span-6">
                    <Input
                        value={emailHTTPBaseURL}
                        onChange={(event) => setEmailHTTPBaseURL(event.target.value)}
                        onBlur={() => handleSave(
                            SettingKey.EmailHTTPBaseURL,
                            emailHTTPBaseURL,
                            initialEmailHTTPBaseURL.current
                        )}
                        placeholder={t('emailVerification.httpBaseUrlPlaceholder')}
                        aria-label={t('emailVerification.httpBaseUrl')}
                        className="rounded-xl"
                    />
                    <Input
                        value={emailHTTPFrom}
                        onChange={(event) => setEmailHTTPFrom(event.target.value)}
                        onBlur={() => handleSave(
                            SettingKey.EmailHTTPFrom,
                            emailHTTPFrom,
                            initialEmailHTTPFrom.current
                        )}
                        placeholder={t('emailVerification.httpFromPlaceholder')}
                        aria-label={t('emailVerification.httpFrom')}
                        className="rounded-xl"
                    />
                    <Input
                        type="password"
                        value={emailHTTPAdminAuth}
                        onChange={(event) => setEmailHTTPAdminAuth(event.target.value)}
                        onBlur={() => handleSave(
                            SettingKey.EmailHTTPAdminAuth,
                            emailHTTPAdminAuth,
                            initialEmailHTTPAdminAuth.current
                        )}
                        placeholder={isSecretKept(initialEmailHTTPAdminAuth.current) ? t('emailVerification.passwordKeptPlaceholder') : t('emailVerification.httpAdminAuthPlaceholder')}
                        aria-label={t('emailVerification.httpAdminAuth')}
                        autoComplete="new-password"
                        className="rounded-xl"
                    />
                    <Input
                        type="password"
                        value={emailHTTPSiteAuth}
                        onChange={(event) => setEmailHTTPSiteAuth(event.target.value)}
                        onBlur={() => handleSave(
                            SettingKey.EmailHTTPSiteAuth,
                            emailHTTPSiteAuth,
                            initialEmailHTTPSiteAuth.current
                        )}
                        placeholder={isSecretKept(initialEmailHTTPSiteAuth.current) ? t('emailVerification.passwordKeptPlaceholder') : t('emailVerification.httpSiteAuthPlaceholder')}
                        aria-label={t('emailVerification.httpSiteAuth')}
                        autoComplete="new-password"
                        className="rounded-xl"
                    />
                </div>
                )}
            </div>
        </SystemCard>
    );
}
