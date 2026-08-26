import { Body, Controller, Delete, Get, HttpCode, Param, Post, Query } from '@nestjs/common';

export class CreateProjectDto {
  name: string;
  ownerId: string;
  archived?: boolean;
}

export class ProjectResponse {
  id: string;
  name: string;
  memberCount: number;
  createdAt: Date;
}

@Controller('projects')
export class ProjectsController {
  @Get()
  list(@Query('search') search: string, @Query('limit') limit: number): ProjectResponse[] {
    return [];
  }

  @Get(':projectId')
  findOne(@Param('projectId') projectId: string): Promise<ProjectResponse> {
    return null;
  }

  @Post()
  create(@Body() dto: CreateProjectDto): ProjectResponse {
    return null;
  }

  @Delete(':projectId')
  @HttpCode(204)
  remove(@Param('projectId') projectId: string): void {}
}
