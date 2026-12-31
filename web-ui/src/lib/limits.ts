/**
 * The server's product limits the console checks before it sends a file
 * or names in a text, in bytes. Sizes are decimal (1 kB = 1000 bytes), so
 * a limit reads as a round figure through formatBytes ("25 MB").
 *
 * The server holds the same numbers in its constants; Go tests (the
 * webuilimits_test.go files, through neodesk-server/internal/webuilimits)
 * read this file and fail when the two differ, so there is no second copy
 * to keep in step by hand.
 */
export const LIMITS = {
	/** users.importcsv maxImportBytes: a CSV of accounts to import */
	usersImportBytes: 1_000_000,
	/** devicefields.MaxImportBytes: a CSV of device field values */
	deviceFieldsImportBytes: 2_000_000,
	/** branding.LogoMaxBytes: a logo or another picture of the branding */
	brandingLogoBytes: 2_000_000,
	/** branding.BackgroundMaxBytes: a sign-in background */
	brandingBackgroundBytes: 8_000_000,
	/** the API's brandingMaxLogoBytes: the logo and icon NeoDesk Desktop and the Companion take */
	clientLogoBytes: 512_000,
	/** tickets maxAttachmentSize: a ticket attachment */
	ticketAttachmentBytes: 25_000_000,
	/** chat maxFileSize: a file sent in a chat */
	chatFileBytes: 50_000_000,
	/** avatars.MaxAvatarBytes: a profile picture */
	avatarBytes: 512_000,
	/** servermgmt.ReadPreviewBytes: what the server file viewer shows of a file */
	serverFilePreviewBytes: 256_000,
	/** integrations.ExcerptBytes: what a delivery keeps of the receiver's answer */
	webhookExcerptBytes: 1_000,
	/** the speed test's default download */
	speedTestBytes: 1_000_000,
	/** mailintake.MaxMailSize: a mail tickets by mail takes */
	mailIntakeMailBytes: 40_000_000
} as const;
