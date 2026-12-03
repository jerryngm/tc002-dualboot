#ifndef TC002_RAMLOG_H
#define TC002_RAMLOG_H

#define STAGING_PAGE_PA   0x23FE1000UL
#define RAMLOG_PA         0x23FE2000UL
#define RAMLOG_SIZE       0x0000E000UL
#define RAMLOG_MAGIC      0x52414D4CU
#define RAMLOG_HDR_SIZE   16U

int ramlog_dump(const char *root_prefix);

#endif /* TC002_RAMLOG_H */
