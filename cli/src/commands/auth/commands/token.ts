import { Command, program } from 'commander';
import pc from 'picocolors';
import { config } from '../../../core/config.js';
import { BaseCommandOptions } from '../../../core/types/types.js';
import { readConfigFile } from '../../../utils.js';
import { checkAuth } from '../utils.js';

export default (opts: BaseCommandOptions) => {
  // `checkAuth` later puts the access token of the login into `config.apiKey`, so the API key is read before that.
  const hasApiKey = Boolean(config.apiKey);

  const command = new Command('token');
  command.description('Prints the access token of the logged in user, and renews it first if it has expired.');

  command.action(async () => {
    if (hasApiKey) {
      program.error(
        pc.red(
          'COSMO_API_KEY is set. An API key is not the access token of a user. Unset COSMO_API_KEY and run the command again.',
        ),
      );
    }

    if (!readConfigFile().accessToken) {
      program.error(pc.red('You are not logged in. Please run `wgc auth login`.'));
    }

    try {
      await checkAuth(false);
    } catch (e: any) {
      program.error(pc.red(`Could not renew your login. Please run \`wgc auth login\`. ${e.message}`));
    }

    if (!config.apiKey) {
      program.error(pc.red('Your login has expired. Please run `wgc auth login`.'));
    }

    console.log(config.apiKey);
  });

  return command;
};
